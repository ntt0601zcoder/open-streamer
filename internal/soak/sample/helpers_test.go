package sample_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// canary is a secret that the guard of fixtureOptions knows.
const canary = "canary-7f3a91d2"

// fakeExec stands for the programs of the host. A journal is keyed by the
// base name of the cursor file that asks for it.
type fakeExec struct {
	soaktest.Recorder[[]string]
	journals map[string]string
	fails    map[string]error  // by the program's name
	prints   map[string]string // in place of what run gives
}

func (f *fakeExec) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.Record(append([]string{name}, args...))
	if err := f.fails[name]; err != nil {
		return nil, err
	}
	if out, ok := f.prints[name]; ok {
		return []byte(out), nil
	}
	switch name {
	case "systemctl":
		return []byte("MainPID=1000\nNRestarts=2\n"), nil
	case "nvidia-smi":
		return []byte("2\n"), nil
	case "timedatectl":
		return []byte("yes\n"), nil
	case "journalctl":
		return []byte(f.journals[filepath.Base(cursorOf(args))]), nil
	}
	return nil, errors.New("no such program")
}

// calls are the argument lists that a program was given.
func (f *fakeExec) calls(name string) [][]string {
	return slices.DeleteFunc(f.All(), func(c []string) bool { return c[0] != name })
}

func cursorOf(args []string) string {
	i := slices.Index(args, "--cursor-file")
	if i < 0 || i+1 == len(args) {
		return ""
	}
	return args[i+1]
}

// fixtureOptions are the options of a sampler of the fixture tree and of the
// API at url.
func fixtureOptions(url string, timeout time.Duration) sample.Options {
	return sample.Options{
		API: url, User: soak.User(soaktest.Viewer), Editor: soak.User(soaktest.Editor), Timeout: timeout,
		Proc: filepath.Join("testdata", "proc"), Sys: filepath.Join("testdata", "sys"), DiskPath: ".",
		Unit: "openstreamer", Exec: (&fakeExec{}).run, NVENC: true, StateDir: "state",
		Guard: soak.NewGuard(soak.InstallLayout().Paths(), canary),
	}
}

// answer is a handler that writes body.
func answer(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
}

// exposition is a small /metrics body: kept families, and one that is not.
const exposition = `# HELP go_goroutines The goroutines.
# TYPE go_goroutines gauge
go_goroutines 42
# HELP openstreamer_stream_restarts_total Rebuilds.
# TYPE openstreamer_stream_restarts_total counter
openstreamer_stream_restarts_total{stream="abr-sw",reason="failure"} 3
openstreamer_stream_restarts_total{stream="abr-sw",reason="edit"} 1
# HELP openstreamer_track_bytes_total Bytes.
# TYPE openstreamer_track_bytes_total counter
openstreamer_track_bytes_total{stream="abr-sw",hub="source",track="0",kind="video"} 77
`

// cleanAPI are handlers that answer as a clean server does.
func cleanAPI() map[string]http.HandlerFunc {
	body := func(name string) http.HandlerFunc { return answer(string(soaktest.Body(name))) }
	return map[string]http.HandlerFunc{
		"GET /healthz":         answer("ok"),
		"GET /metrics":         answer(exposition),
		"GET /api/v1/status":   body("status.json"),
		"GET /api/v1/sessions": body("sessions.json"),
		"GET /api/v1/streams":  body("streams.json"),
		"GET /api/v1/policies": body("policies.json"),
		"GET /api/v1/config":   body("config.yaml"),
	}
}

// with is handlers with one replaced.
func with(handlers map[string]http.HandlerFunc, pattern string, h http.HandlerFunc) map[string]http.HandlerFunc {
	handlers[pattern] = h
	return handlers
}

// entry is a line of journalctl -o json, as the unit's process writes it.
// over replaces fields; a nil value leaves one out.
func entry(t *testing.T, message any, over map[string]any) string {
	t.Helper()
	e := map[string]any{
		"__CURSOR": "s=0a1b;i=1;b=2c3d;m=4e5f;t=6a7b;x=8c9d", "__REALTIME_TIMESTAMP": "1797996741839398",
		"_TRANSPORT": "stdout", "_COMM": "openstreamer", "_PID": "1000", "PRIORITY": "6",
		"_CMDLINE":        "/usr/local/bin/openstreamer -config /etc/openstreamer/openstreamer.yaml",
		"_EXE":            "/usr/local/lib/openstreamer/openstreamer",
		"_SYSTEMD_CGROUP": "/system.slice/openstreamer.service", "_SYSTEMD_UNIT": "openstreamer.service",
		"MESSAGE": message,
	}
	for k, v := range over {
		if v == nil {
			delete(e, k)
		} else {
			e[k] = v
		}
	}
	b, err := json.Marshal(e)
	must(t, err)
	return string(b) + "\n"
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// procTree is a copy of the fixture tree with some files replaced.
func procTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	must(t, os.CopyFS(root, os.DirFS(filepath.Join("testdata", "proc"))))
	writeTree(t, root, files)
	return root
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		must(t, os.MkdirAll(filepath.Dir(path), 0o700))
		must(t, os.WriteFile(path, []byte(text), 0o600))
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	must(t, err)
	return string(b)
}

func hasArgs(call []string, args ...string) bool {
	return strings.Contains(" "+strings.Join(call, " ")+" ", " "+strings.Join(args, " ")+" ")
}
