package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// runTool runs one command line of tl.
func runTool(t *testing.T, tl *tool, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	code = tl.run(t.Context(), args, &out, &errs)
	return code, out.String(), errs.String()
}

// savePlan is a new data directory that holds the files of p.
func savePlan(t *testing.T, p soak.Plan) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, p.Save(dir))
	return dir
}

// tree is every file below dir with its mode and its text.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, name)
		if err != nil {
			return err
		}
		var b []byte
		if d.Type().IsRegular() {
			if b, err = os.ReadFile(name); err != nil {
				return err
			}
		}
		out[rel] = info.Mode().String() + " " + string(b)
		return nil
	}))
	return out
}

func TestUsage(t *testing.T) {
	const host = "/srv/private/place"
	for _, tc := range []struct {
		name string
		args []string
		want string // in the message
	}{
		{"no subcommand", nil, "report, verdict, profile or stop"},
		{"an unknown subcommand", []string{host}, "init, release"},
		{"an unknown flag before the subcommand", []string{"-data=" + host, "release"}, "init, release"},
		{"an unknown flag", []string{"preflight", "-place=" + host}, "not defined"},
		{"a flag without a value", []string{"release", "-sums", host, "-archive"}, "-archive"},
		{"no data directory", []string{"release", "-archive", host, "-sums", host}, "-data"},
		{"no archive", []string{"release", "-data", host, "-sums", host}, "-archive"},
		{"no sums", []string{"release", "-data", host, "-archive", host}, "-sums"},
		{"preflight without a data directory", []string{"preflight"}, "-data"},
		{"an argument after the flags", []string{"preflight", "-data", host, host}, "no argument"},
		{"init without a version", []string{"init", "-data", host}, "-version"},
		{"run without a data directory", []string{"run", "-unit", host}, "-data"},
		{"mark without a kind", []string{"mark", "-data", host}, "-kind"},
		{"grade without a finding", []string{"grade", "-data", host}, "-finding"},
		{"a day that is no number", []string{"report", "-data", host, "-day", host}, "-day"},
		{"verdict without a data directory", []string{"verdict"}, "-data"},
		{"profile without a data directory", []string{"profile"}, "-data"},
		{"stop with a flag", []string{"stop", "-data", host}, "not defined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runTool(t, newTool(), tc.args...)
			require.Equal(t, 2, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, tc.want)
			require.NotContains(t, stderr, "private")
			require.Equal(t, 1, strings.Count(stderr, "\n"), "one line")
		})
	}

	for _, tc := range []struct {
		args, want []string
	}{
		{[]string{"-h"}, []string{
			"ossoak init", "ossoak release", "ossoak preflight", "ossoak run", "ossoak mark", "ossoak grade", "ossoak report",
			"ossoak verdict", "ossoak profile", "ossoak stop",
		}},
		{[]string{"release", "-h"}, []string{"usage: ossoak release", "-data", "-archive", "-sums"}},
		{[]string{"preflight", "-help"}, []string{"usage: ossoak preflight", "-data"}},
	} {
		code, stdout, stderr := runTool(t, newTool(), tc.args...)
		require.Equal(t, 0, code)
		require.Empty(t, stdout)
		for _, w := range tc.want {
			require.Contains(t, stderr, w)
		}
	}
}

// A data directory without a plan is a failure, not a usage error, and its
// message names the file alone.
func TestNoPlan(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"preflight", "-data", dir},
		{"release", "-data", dir, "-archive", dir, "-sums", dir},
		{"run", "-data", dir},
		{"mark", "-data", dir, "-kind", "stop-clock"},
		{"report", "-data", dir},
		{"verdict", "-data", dir},
		{"profile", "-data", dir},
	} {
		code, stdout, stderr := runTool(t, newTool(), args...)
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Contains(t, stderr, "plan.json")
		require.NotContains(t, stderr, dir)
	}
}

const (
	fakeTop    = "open-streamer-v9.9.9-linux-amd64"
	fakeServer = "#!/bin/sh\n[ \"$1\" = -version ] && echo v9.9.9\n"
)

// file, dir and link are entries of a fake archive.
func file(name, body string, mode int64) tar.Header {
	return tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode, Size: int64(len(body)), Linkname: body}
}

func dir(name string) tar.Header {
	return tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755}
}

func link(name, target string) tar.Header {
	return tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777}
}

// server is the entry of the fake server.
func server(body string) tar.Header { return file(fakeTop+"/openstreamer", body, 0o755) }

// download writes an archive of entries and its SHA256SUMS, and returns
// their paths and the archive's SHA-256. A file's text is in its Linkname.
func download(t *testing.T, name string, entries ...tar.Header) (archive, sums, sum string) {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	for _, h := range entries {
		body := ""
		if h.Typeflag == tar.TypeReg {
			body, h.Linkname = h.Linkname, ""
		}
		require.NoError(t, tw.WriteHeader(&h))
		_, err := tw.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, zw.Close())
	return writeDownload(t, name, b.Bytes())
}

// writeDownload is download for the archive's bytes.
func writeDownload(t *testing.T, name string, b []byte) (archive, sums, sum string) {
	t.Helper()
	d := t.TempDir()
	archive, sums = filepath.Join(d, name), filepath.Join(d, "SHA256SUMS")
	require.NoError(t, os.WriteFile(archive, b, 0o600))
	h := sha256.Sum256(b)
	sum = hex.EncodeToString(h[:])
	text := strings.Repeat("0", 64) + "  another.tar.gz\n" + sum + "  " + name + "\n"
	require.NoError(t, os.WriteFile(sums, []byte(text), 0o600))
	return archive, sums, sum
}

func TestReleaseChecksAndRecords(t *testing.T) {
	plan := soak.Plan{Version: "v9.9.8", APIHost: "127.0.0.1", Ports: soak.DefaultPorts(), Layout: soak.InstallLayout(), NVENC: true}
	data := savePlan(t, plan)
	name := fakeTop + ".tar.gz"
	archive, sums, sum := download(
		t, name,
		dir(fakeTop+"/"), server(fakeServer), file(fakeTop+"/lib/libx.so.1", "x", 0o644),
		link(fakeTop+"/lib/libx.so", "libx.so.1"), link(fakeTop+"/ostranscoder", "lib/libx.so"),
		link(fakeTop+"/lib/server", "../openstreamer"),
	)

	// A wrong line, no line and two lines change nothing.
	before := tree(t, data)
	good, err := os.ReadFile(sums)
	require.NoError(t, err)
	for _, text := range []string{
		strings.Repeat("0", 64) + "  " + name + "\n",
		strings.Repeat("0", 64) + "  another.tar.gz\n",
		"",
		"not a sum  " + name + "\n",
		string(good) + strings.Repeat("0", 64) + " *" + name + "\n",
	} {
		require.NoError(t, os.WriteFile(sums, []byte(text), 0o600))
		code, stdout, stderr := runTool(t, newTool(), "release", "-data", data, "-archive", archive, "-sums", sums)
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Contains(t, stderr, "-sums")
		require.NotContains(t, stderr, filepath.Dir(sums))
		require.Equal(t, before, tree(t, data))
	}

	require.NoError(t, os.WriteFile(sums, good, 0o600))
	code, stdout, stderr := runTool(t, newTool(), "release", "-data", data, "-archive", archive, "-sums", sums)
	require.Equal(t, 0, code, stderr)
	require.Equal(t, "v9.9.9\n"+sum+"\n", stdout)
	require.Empty(t, stderr)

	top := filepath.Join(data, "release", fakeTop)
	got, err := os.ReadFile(filepath.Join(top, "openstreamer"))
	require.NoError(t, err)
	require.Equal(t, fakeServer, string(got))
	for f, mode := range map[string]fs.FileMode{"openstreamer": 0o100, "lib/libx.so.1": 0} {
		info, err := os.Stat(filepath.Join(top, f))
		require.NoError(t, err)
		require.Equal(t, mode, info.Mode()&0o100, f)
	}
	got, err = os.ReadFile(filepath.Join(top, "ostranscoder"))
	require.NoError(t, err)
	require.Equal(t, "x", string(got))
	left, err := os.ReadDir(filepath.Join(data, "release"))
	require.NoError(t, err)
	require.Len(t, left, 1, "only the top directory")

	want := plan
	want.Version, want.Archive, want.ArchiveSHA256, want.ReleaseDir = "v9.9.9", name, sum, top
	saved, err := soak.LoadPlan(data)
	require.NoError(t, err)
	require.Equal(t, want, saved)
	env, err := os.ReadFile(filepath.Join(data, "plan.env"))
	require.NoError(t, err)
	require.Contains(t, string(env), "version=v9.9.9\n")
	require.Contains(t, string(env), "archive="+name+"\n")
	require.Contains(t, string(env), "archive_sha256="+sum+"\n")

	// The top directory is there now.
	before = tree(t, data)
	code, _, stderr = runTool(t, newTool(), "release", "-data", data, "-archive", archive, "-sums", sums)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "already")
	require.Equal(t, before, tree(t, data))
}

// ReleaseDir is absolute whatever -data is: the guard looks for it.
func TestReleaseRelativeData(t *testing.T) {
	data := savePlan(t, soak.Plan{})
	archive, sums, _ := download(t, fakeTop+".tar.gz", server(fakeServer))
	t.Chdir(data)
	code, _, stderr := runTool(t, newTool(), "release", "-data", ".", "-archive", archive, "-sums", sums)
	require.Equal(t, 0, code, stderr)
	p, err := soak.LoadPlan(data)
	require.NoError(t, err)
	require.True(t, filepath.IsAbs(p.ReleaseDir))
	require.FileExists(t, filepath.Join(p.ReleaseDir, "openstreamer"))
}

func TestReleaseRefusesUnsafeEntries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []tar.Header
		want    string
	}{
		{"an absolute name", []tar.Header{server(fakeServer), file("/etc/x", "x", 0o644)}, "absolute"},
		{"a .. element", []tar.Header{server(fakeServer), file("a/../../x", "x", 0o644)}, "'..'"},
		{"a .. element inside the top directory", []tar.Header{server(fakeServer), file(fakeTop+"/a/../x", "x", 0o644)}, "'..'"},
		{"two top directories", []tar.Header{server(fakeServer), file("another/x", "x", 0o644)}, "one top directory"},
		{"a file beside the top directory", []tar.Header{server(fakeServer), file("x", "x", 0o644)}, "one top directory"},
		{"no entry", nil, "one top directory"},
		{"a link to /etc", []tar.Header{server(fakeServer), link(fakeTop+"/x", "/etc")}, "link"},
		{"a link out of the top directory", []tar.Header{server(fakeServer), link(fakeTop+"/x", "../../x")}, "link"},
		{"a link to its neighbour", []tar.Header{server(fakeServer), link(fakeTop+"/x", "../x")}, "link"},
		{
			"a link to a neighbour whose name starts with the top directory's",
			[]tar.Header{server(fakeServer), link(fakeTop+"/x", "../"+fakeTop+"-x/y")},
			"link",
		},
		{"a link with no target", []tar.Header{server(fakeServer), link(fakeTop+"/x", "")}, "link"},
		{
			// Read as text, x is a/b/y; on the disk, d/.. is above the top directory.
			"a link out through another link",
			[]tar.Header{
				server(fakeServer), dir(fakeTop + "/a"), dir(fakeTop + "/a/b"),
				link(fakeTop+"/a/b/d", "../.."), link(fakeTop+"/x", "a/b/d/../y"),
			},
			"link",
		},
		{
			"a file through a link",
			[]tar.Header{server(fakeServer), link(fakeTop+"/d", "."), file(fakeTop+"/d/x", "x", 0o644)},
			"twice",
		},
		{
			"a link over a directory",
			[]tar.Header{server(fakeServer), file(fakeTop+"/d/x", "x", 0o644), link(fakeTop+"/d", ".")},
			"twice",
		},
		{"a file twice", []tar.Header{server(fakeServer), server(fakeServer)}, "twice"},
		{
			"a hard link",
			[]tar.Header{server(fakeServer), {Typeflag: tar.TypeLink, Name: fakeTop + "/x", Linkname: fakeTop + "/openstreamer"}},
			"type",
		},
		{"a pipe", []tar.Header{server(fakeServer), {Typeflag: tar.TypeFifo, Name: fakeTop + "/x"}}, "type"},
		{"another archive's directory", []tar.Header{file("open-streamer-v9.9.8-linux-amd64/openstreamer", fakeServer, 0o755)}, "name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := savePlan(t, soak.Plan{})
			require.NoError(t, os.Mkdir(filepath.Join(data, "release"), 0o755))
			before := tree(t, data)
			archive, sums, _ := download(t, fakeTop+".tar.gz", tc.entries...)
			code, stdout, stderr := runTool(t, newTool(), "release", "-data", data, "-archive", archive, "-sums", sums)
			require.Equal(t, 1, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, "-archive")
			require.Contains(t, stderr, tc.want)
			require.NotContains(t, stderr, "etc")
			require.Equal(t, before, tree(t, data))
		})
	}
}

// What fails once the files are written leaves nothing behind either.
func TestReleaseUndone(t *testing.T) {
	name := fakeTop + ".tar.gz"
	for _, tc := range []struct {
		name    string
		entries []tar.Header
		want    string
	}{
		{"no server", []tar.Header{file(fakeTop+"/x", "x", 0o644)}, "-version"},
		{"a server that fails", []tar.Header{server("#!/bin/sh\nexit 3\n")}, "exit status 3"},
		{"a server that cannot run", []tar.Header{file(fakeTop+"/openstreamer", fakeServer, 0o644)}, "permission denied"},
		{"a server of another version", []tar.Header{server("#!/bin/sh\necho v9.9.90\n")}, "version"},
		{"a server whose version starts the archive's", []tar.Header{server("#!/bin/sh\necho v9.9\n")}, "version"},
		{"a server that prints nothing", []tar.Header{server("#!/bin/sh\n")}, "version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := savePlan(t, soak.Plan{})
			require.NoError(t, os.Mkdir(filepath.Join(data, "release"), 0o755))
			before := tree(t, data)
			archive, sums, _ := download(t, name, tc.entries...)
			code, stdout, stderr := runTool(t, newTool(), "release", "-data", data, "-archive", archive, "-sums", sums)
			require.Equal(t, 1, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, tc.want)
			require.NotContains(t, stderr, data)
			require.Equal(t, before, tree(t, data))
		})
	}

	t.Run("a plan that cannot be saved", func(t *testing.T) {
		data := savePlan(t, soak.Plan{})
		archive, sums, _ := download(t, name, server(fakeServer))
		tl := newTool()
		tl.exec = func(context.Context, string, ...string) ([]byte, error) {
			// A directory in the place of plan.json.
			require.NoError(t, os.Remove(filepath.Join(data, "plan.json")))
			require.NoError(t, os.Mkdir(filepath.Join(data, "plan.json"), 0o755))
			return []byte("v9.9.9\n"), nil
		}
		code, _, stderr := runTool(t, tl, "release", "-data", data, "-archive", archive, "-sums", sums)
		require.Equal(t, 1, code)
		require.NotContains(t, stderr, data)
		require.NoDirExists(t, filepath.Join(data, "release", fakeTop))
	})

	t.Run("a plan.env that cannot be saved", func(t *testing.T) {
		plan := soak.Plan{Version: "v9.9.8", APIHost: "127.0.0.1"}
		data := savePlan(t, plan)
		require.NoError(t, os.Remove(filepath.Join(data, "plan.env")))
		require.NoError(t, os.Mkdir(filepath.Join(data, "plan.env"), 0o755))
		archive, sums, _ := download(t, name, server(fakeServer))
		code, _, stderr := runTool(t, newTool(), "release", "-data", data, "-archive", archive, "-sums", sums)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "plan.env")
		require.NotContains(t, stderr, data)
		require.NoDirExists(t, filepath.Join(data, "release", fakeTop))
		saved, err := soak.LoadPlan(data)
		require.NoError(t, err)
		require.Equal(t, plan, saved, "the plan names no directory that is gone")
	})

	t.Run("not an archive", func(t *testing.T) {
		data := savePlan(t, soak.Plan{})
		archive, sums, _ := writeDownload(t, name, []byte("not gzip"))
		code, _, stderr := runTool(t, newTool(), "release", "-data", data, "-archive", archive, "-sums", sums)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "-archive")
	})

	t.Run("interrupted", func(t *testing.T) {
		data := savePlan(t, soak.Plan{})
		before := tree(t, data)
		archive, sums, _ := download(t, name, server(fakeServer))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var out, errs bytes.Buffer
		require.Equal(t, 1, newTool().run(ctx, []string{"release", "-data", data, "-archive", archive, "-sums", sums}, &out, &errs))
		require.Equal(t, before, tree(t, data))
	})

	t.Run("no files", func(t *testing.T) {
		data := savePlan(t, soak.Plan{})
		archive, sums, _ := download(t, name, server(fakeServer))
		for _, tc := range []struct{ archive, sums, want string }{
			{filepath.Join(data, "none"), sums, "-archive"},
			{archive, filepath.Join(data, "none"), "-sums"},
		} {
			code, _, stderr := runTool(t, newTool(), "release", "-data", data, "-archive", tc.archive, "-sums", tc.sums)
			require.Equal(t, 1, code)
			require.Contains(t, stderr, tc.want+": no such file")
			require.NotContains(t, stderr, data)
		}
	})
}

// fakeHost is a host that passes every check, and the tool that reads it.
// A test spoils one thing of it.
type fakeHost struct {
	t    *testing.T
	tl   *tool
	root string
	plan soak.Plan
	// answers are what each command prints, by its name and first argument
	// that is no flag; a missing one fails.
	answers map[string]string
	// busy are the ticks that pass during the window, by the columns of
	// /proc/stat: user, nice, system, idle, iowait, irq, softirq, steal,
	// guest and guest_nice.
	busy [10]int
	cpus int
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	h := &fakeHost{t: t, tl: newTool(), root: t.TempDir()}
	h.plan = soak.Plan{
		// A port of 0 is always free.
		APIHost: "127.0.0.1", Images: soak.PinnedImages(), NVENC: true, ArchiveSHA256: strings.Repeat("0", 64),
		Layout: soak.InstallLayout().Under(h.root),
	}
	h.busy, h.cpus = [10]int{100, 400, 0, 500}, 8
	h.answers = map[string]string{
		"docker image": "sha256:0\n", "docker ps": "", "nvidia-smi": "0\n", "getconf CLK_TCK": "100\n",
		"df": "     Avail\n60000000000\n70000000000\n", "systemctl list-unit-files": "",
	}
	h.write("proc/meminfo", "MemTotal:       15728640 kB\nMemFree:         1048576 kB\nMemAvailable:    9437184 kB\n")
	h.write("proc/self/comm", "ossoak\n")
	h.write("proc/42/comm", "bash\n")
	h.write("sys/class/power_supply/AC0/type", "Mains\n")
	h.write("sys/class/power_supply/AC0/online", "1\n")
	h.write("sys/class/power_supply/BAT0/type", "Battery\n")

	h.tl.root = h.root
	h.tl.exec = func(_ context.Context, name string, args ...string) ([]byte, error) {
		key := name
		for _, a := range args {
			if !strings.HasPrefix(a, "-") && name != "df" {
				key += " " + a
				break
			}
		}
		out, ok := h.answers[key]
		if !ok {
			return nil, errors.New("no such command")
		}
		return []byte(out), nil
	}
	h.tl.lookupUser = func(name string) error { return user.UnknownUserError(name) }
	h.tl.sleep = func(_ context.Context, d time.Duration) error {
		require.Equal(t, time.Minute, d)
		h.stat(h.busy)
		return nil
	}
	return h
}

// write writes a file of the fake host.
func (h *fakeHost) write(name, text string) {
	h.t.Helper()
	name = filepath.Join(h.root, name)
	require.NoError(h.t, os.MkdirAll(filepath.Dir(name), 0o755))
	require.NoError(h.t, os.WriteFile(name, []byte(text), 0o600))
}

// stat writes /proc/stat, with ticks more than at the start.
func (h *fakeHost) stat(ticks [10]int) {
	text := "cpu "
	for _, n := range ticks {
		text += fmt.Sprintf(" %d", 1000+n)
	}
	text += "\n"
	for i := range h.cpus {
		text += fmt.Sprintf("cpu%d 1 1 1 1 0 0 0 0 0 0\n", i)
	}
	h.write("proc/stat", text+"intr 1\n")
}

// preflight runs the checks, and returns the exit code and each line by its
// check's name, without the name.
func (h *fakeHost) preflight() (int, map[string]string) {
	h.t.Helper()
	h.stat([10]int{})
	data := savePlan(h.t, h.plan)
	code, stdout, stderr := runTool(h.t, h.tl, "preflight", "-data", data)
	require.Empty(h.t, stderr)
	require.NotContains(h.t, stdout, h.root)
	require.NotContains(h.t, stdout, data)
	require.NotContains(h.t, stdout, "/", "no path")
	lines := map[string]string{}
	for line := range strings.Lines(stdout) {
		f := strings.Fields(line)
		require.Contains(h.t, []string{"ok", "FAIL"}, f[0])
		name, detail, ok := strings.Cut(strings.Join(f[1:], " "), ": ")
		require.True(h.t, ok, line)
		if strings.HasPrefix(name, "port ") {
			name += " " + detail[:strings.LastIndex(detail, ", ")]
		}
		require.NotContains(h.t, lines, name)
		lines[name] = f[0] + " " + detail
	}
	return code, lines
}

// fails runs the checks, wants the check name alone to fail, with want in
// its line, and returns the line.
func (h *fakeHost) fails(name string, want ...string) {
	h.t.Helper()
	code, lines := h.preflight()
	require.Equal(h.t, 1, code)
	require.Contains(h.t, lines, name)
	for n, line := range lines {
		require.Equal(h.t, n == name, strings.HasPrefix(line, "FAIL"), "%s: %s", n, line)
	}
	for _, w := range want {
		require.Contains(h.t, lines[name], w)
	}
}

func TestPreflightOK(t *testing.T) {
	h := newFakeHost(t)
	code, lines := h.preflight()
	require.Equal(t, 0, code, lines)
	require.Len(t, lines, len(h.plan.Ports.List())+13)

	// A plan without the NVENC ladder does not ask for the GPU.
	h = newFakeHost(t)
	h.plan.NVENC = false
	delete(h.answers, "nvidia-smi")
	code, lines = h.preflight()
	require.Equal(t, 0, code, lines)
}

func TestPreflightHostBaseline(t *testing.T) {
	const load = "host load"
	t.Run("40 percent busy", func(t *testing.T) {
		h := newFakeHost(t)
		h.busy = [10]int{300, 0, 100, 600}
		h.fails(load, "40.0 %")
	})
	t.Run("30 percent busy", func(t *testing.T) {
		h := newFakeHost(t)
		h.busy = [10]int{300, 0, 0, 700}
		h.fails(load, "30.0 %")
	})
	t.Run("10 percent busy", func(t *testing.T) {
		h := newFakeHost(t)
		h.busy = [10]int{100, 0, 0, 900}
		code, lines := h.preflight()
		require.Equal(t, 0, code)
		require.Contains(t, lines[load], "ok ")
		require.Contains(t, lines[load], "10.0 %")
	})
	t.Run("every column", func(t *testing.T) {
		h := newFakeHost(t)
		// The guests' 200 are in user and nice already.
		h.busy = [10]int{100, 100, 50, 400, 200, 50, 50, 50, 100, 100}
		h.fails(load, "30.0 %")
	})
	t.Run("a stat that stands still", func(t *testing.T) {
		h := newFakeHost(t)
		h.busy = [10]int{}
		h.fails(load)
	})
	t.Run("interrupted", func(t *testing.T) {
		h := newFakeHost(t)
		h.stat([10]int{})
		ctx, cancel := context.WithCancel(t.Context())
		h.tl.sleep = func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		}
		var out, errs bytes.Buffer
		require.Equal(t, 1, h.tl.run(ctx, []string{"preflight", "-data", savePlan(t, h.plan)}, &out, &errs))
		require.NotContains(t, out.String(), load)
		require.Contains(t, errs.String(), "interrupted")
	})
	t.Run("another server's child", func(t *testing.T) {
		h := newFakeHost(t)
		h.write("proc/77/comm", "ostranscoder\n")
		h.fails("other servers", "1 processes")
	})
	t.Run("another server and its child", func(t *testing.T) {
		h := newFakeHost(t)
		h.write("proc/76/comm", "openstreamer\n")
		h.write("proc/77/comm", "ostranscoder\n")
		h.fails("other servers", "2 processes")
	})
	t.Run("a user unit", func(t *testing.T) {
		h := newFakeHost(t)
		h.answers["systemctl list-unit-files"] = "openstreamer-preview.service enabled enabled\n"
		h.fails("user units", "1 ")
	})
	t.Run("memory", func(t *testing.T) {
		h := newFakeHost(t)
		h.write("proc/meminfo", "MemAvailable:    6291456 kB\n")
		h.fails("memory", "6.0 GiB")
		h.write("proc/meminfo", "MemAvailable:    9437184 kB\n")
		_, lines := h.preflight()
		require.Contains(t, lines["memory"], "ok 9.0 GiB")
	})
	t.Run("the API's port on its own address", func(t *testing.T) {
		var lc net.ListenConfig
		l, err := lc.Listen(t.Context(), "tcp", "127.0.0.2:0")
		if err != nil {
			t.Skip("127.0.0.2 is no address of this host")
		}
		defer func() { _ = l.Close() }()
		h := newFakeHost(t)
		h.plan.APIHost = "127.0.0.2"
		h.plan.Ports.API = l.Addr().(*net.TCPAddr).Port
		h.fails("port "+strconv.Itoa(h.plan.Ports.API)+" tcp server.api.listen", "in use")
	})
}

func TestPreflightPorts(t *testing.T) {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	port := c.LocalAddr().(*net.UDPAddr).Port
	h := newFakeHost(t)
	h.plan.Ports.SRT = port
	h.fails(fmt.Sprintf("port %d udp server.srt.listen", port), "in use")

	// The checks leave no port bound.
	require.NoError(t, c.Close())
	code, _ := h.preflight()
	require.Equal(t, 0, code)
	code, _ = h.preflight()
	require.Equal(t, 0, code)
}

// TestPreflightFails spoils one thing at a time.
func TestPreflightFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(h *fakeHost)
		check string
		want  string
	}{
		{"no images", func(h *fakeHost) { delete(h.answers, "docker image") }, "images", "ffmpeg, mediamtx, playwright"},
		{"a container", func(h *fakeHost) { h.answers["docker ps"] = "osv2-soak-mtx\nmy-osv2-soak-x\n" }, "containers", "1 "},
		{"no docker", func(h *fakeHost) { delete(h.answers, "docker ps") }, "containers", "docker"},
		{"a server binary", func(h *fakeHost) { h.write("usr/local/bin/openstreamer", "") }, "install", "the server"},
		{"a config", func(h *fakeHost) { h.write("etc/openstreamer/x", "") }, "install", "the config directory"},
		{"a state directory", func(h *fakeHost) { h.write("var/lib/openstreamer/x", "") }, "install", "the state directory"},
		{"a media directory", func(h *fakeHost) { h.write("srv/media/x", "") }, "install", "the media directory"},
		{"a user", func(h *fakeHost) { h.tl.lookupUser = func(string) error { return nil } }, "install", "the user openstreamer"},
		{"users that cannot be read", func(h *fakeHost) {
			h.tl.lookupUser = func(string) error { return fs.ErrPermission }
		}, "install", "the user openstreamer"},
		{"no archive", func(h *fakeHost) { h.plan.ArchiveSHA256 = "" }, "archive", "ossoak release"},
		{"an NVENC session", func(h *fakeHost) { h.answers["nvidia-smi"] = "0\n2\n" }, "nvenc", "2 "},
		{"no GPU", func(h *fakeHost) { delete(h.answers, "nvidia-smi") }, "nvenc", "nvidia-smi"},
		{"a GPU without the count", func(h *fakeHost) { h.answers["nvidia-smi"] = "[N/A]\n" }, "nvenc", "nvidia-smi"},
		{"other clock ticks", func(h *fakeHost) { h.answers["getconf CLK_TCK"] = "1000\n" }, "clock ticks", "100"},
		{"on battery", func(h *fakeHost) { h.write("sys/class/power_supply/AC0/online", "0\n") }, "power", "battery"},
		{"a full disk", func(h *fakeHost) { h.answers["df"] = "Avail\n60000000000\n49900000000\n" }, "disk", "49.9 GB"},
		{"no df", func(h *fakeHost) { h.answers["df"] = "Avail\n" }, "disk", "df"},
		{"no meminfo", func(h *fakeHost) { h.write("proc/meminfo", "") }, "memory", "read"},
		{"seven CPUs", func(h *fakeHost) { h.cpus = 7 }, "cpus", "7 "},
		{"no systemd", func(h *fakeHost) { delete(h.answers, "systemctl list-unit-files") }, "user units", "systemctl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost(t)
			tc.spoil(h)
			h.fails(tc.check, tc.want)
		})
	}
}

// A desktop has no power supply to read, and a mouse's battery is no
// battery of the host.
func TestPreflightPowerWithoutBattery(t *testing.T) {
	h := newFakeHost(t)
	require.NoError(t, os.RemoveAll(filepath.Join(h.root, "sys")))
	code, _ := h.preflight()
	require.Equal(t, 0, code)
	h.write("sys/class/power_supply/hid/type", "Battery\n")
	h.write("sys/class/power_supply/hid/scope", "Device\n")
	code, _ = h.preflight()
	require.Equal(t, 0, code)
}

// systemctl list-unit-files exits 1 when nothing matches, and says nothing;
// a failure says why on stderr.
func TestPreflightNoUnitFiles(t *testing.T) {
	h := newFakeHost(t)
	fake := h.tl.exec
	script := "exit 1"
	h.tl.exec = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemctl" {
			return runCommand(ctx, "sh", "-c", script)
		}
		return fake(ctx, name, args...)
	}
	code, _ := h.preflight()
	require.Equal(t, 0, code)
	script = "echo 'Failed to connect to bus' >&2; exit 1"
	h.fails("user units", "systemctl")
}

func TestSleep(t *testing.T) {
	require.NoError(t, sleep(t.Context(), time.Millisecond))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, sleep(ctx, time.Hour), context.Canceled)
}
