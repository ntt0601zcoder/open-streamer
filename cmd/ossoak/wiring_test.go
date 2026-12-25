package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/control"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// initFiles are the files that one real ossoak init wrote, by path: the
// hashes of two passwords take a while.
var initFiles = sync.OnceValues(func() (map[string][]byte, error) {
	dir, err := os.MkdirTemp("", "ossoak-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if code := newTool().run(context.Background(), []string{"init", "-data", dir, "-version", "v2.0.2", "-nvenc"}, io.Discard, io.Discard); code != 0 {
		return nil, fmt.Errorf("init: exit code %d", code)
	}
	out := map[string][]byte{}
	return out, filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, name)
		if err == nil {
			out[rel], err = os.ReadFile(name)
		}
		return err
	})
})

// coData is a new data directory that init made, with the users of the fake
// API and the plan that edit leaves.
func coData(t *testing.T, edit func(p *soak.Plan)) string {
	t.Helper()
	dir := t.TempDir()
	files, err := initFiles()
	require.NoError(t, err)
	for name, b := range files {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), b, 0o600))
	}
	s, err := soak.LoadSecrets(dir)
	require.NoError(t, err)
	s.Editor, s.Viewer = soak.User(soaktest.Editor), soak.User(soaktest.Viewer)
	b, err := json.Marshal(s)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "secrets.json"), b, 0o600))
	if edit != nil {
		p, err := soak.LoadPlan(dir)
		require.NoError(t, err)
		edit(&p)
		require.NoError(t, p.Save(dir))
	}
	return dir
}

// coPort is the port of a fake API.
func coPort(t *testing.T, a *soaktest.API) int {
	t.Helper()
	u, err := url.Parse(a.URL)
	require.NoError(t, err)
	port, err := strconv.Atoi(u.Port())
	require.NoError(t, err)
	return port
}

// coGuard is the guard of a data directory.
func coGuard(t *testing.T, dir string) *soak.Guard {
	t.Helper()
	p, err := soak.LoadPlan(dir)
	require.NoError(t, err)
	g, err := guardOf(dir, p)
	require.NoError(t, err)
	return g
}

// coLedger starts a run in a data directory, by a run-start mark at a time
// and heartbeats every 10 s for d.
func coLedger(t *testing.T, dir string, at time.Time, d time.Duration) {
	t.Helper()
	require.NoError(t, soak.AppendMark(dir, coGuard(t, dir), soak.Mark{Kind: "run-start", At: at, Version: "v2.0.2", Journal: true}))
	coBeats(t, dir, at, 0, d)
}

// coBeats writes the heartbeats of a run that started at at, from from to to.
func coBeats(t *testing.T, dir string, at time.Time, from, to time.Duration) {
	t.Helper()
	l, err := soak.OpenLedger(dir, coGuard(t, dir), nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, l.Close()) }()
	for i := int(from / soak.SampleEvery); i < int(to/soak.SampleEvery); i++ {
		s := soak.Sample{
			At: at.Add(time.Duration(i+1) * soak.SampleEvery), Mono: int64(i+1) * int64(soak.SampleEvery), Boot: "0a0b0c0d", Healthz: true, NVENC: -1,
			Server: soak.Proc{PID: 42, RSS: 1 << 26, Threads: 9, FDs: -1, Start: 10}, Series: 9, Sessions: map[string]int{},
			Metrics: map[string]float64{"process_start_time_seconds": 10}, Host: soak.Host{MemAvail: 1 << 33, NTP: -1}, DiskFree: 1 << 40,
		}
		require.NoError(t, l.Write(soak.Record{Kind: "sample", Sample: &s}))
	}
}

// coMarks are the marks of a data directory's ledger.
func coMarks(t *testing.T, dir string) []soak.Mark {
	t.Helper()
	var out []soak.Mark
	_, err := soak.ScanLedger(dir, soak.Position{}, func(_ soak.Position, r soak.Record) error {
		if r.Mark != nil {
			out = append(out, *r.Mark)
		}
		return nil
	})
	require.NoError(t, err)
	return out
}

func TestInitThenPreflight(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "soak"), t.TempDir()
	h := newFakeHost(t)
	code, stdout, stderr := runTool(t, h.tl, "init", "-data", dir, "-version", "v2.0.2", "-nvenc", "-layout-root", root, "-source-height", "240")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, "18 streams\n", stdout)
	p, err := soak.LoadPlan(dir)
	require.NoError(t, err)
	require.Equal(t, soak.InstallLayout().Under(root), p.Layout)
	require.Equal(t, 240, p.SourceHeight)
	require.Equal(t, soak.DefaultPorts(), p.Ports)
	require.Equal(t, "127.0.0.1", p.APIHost)
	require.FileExists(t, p.Layout.ConfigFile)

	h.stat([10]int{})
	p.Ports = soak.Ports{} // a port of 0 is always free
	require.NoError(t, p.Save(dir))
	code, stdout, _ = runTool(t, h.tl, "preflight", "-data", dir)
	require.Equal(t, 1, code)
	require.Contains(t, stdout, "FAIL archive")
	require.Equal(t, 1, strings.Count(stdout, "FAIL"), stdout)
	p.ArchiveSHA256 = strings.Repeat("0", 64)
	require.NoError(t, p.Save(dir))
	h.stat([10]int{})
	code, stdout, _ = runTool(t, h.tl, "preflight", "-data", dir)
	require.Equal(t, 0, code, stdout)

	// It never writes over a soak.
	code, _, stderr = runTool(t, h.tl, "init", "-data", dir, "-version", "v2.0.2")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "is there already")
	require.NotContains(t, stderr, dir)
}

func TestInitRun(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		streams int
		nvenc   bool
	}{
		{[]string{"-run", "ladders", "-nvenc"}, 6, true},
		{[]string{"-run", "ladders"}, 4, false}, // the answer to SP-B: without the GPU
		{[]string{"-run", "protocols", "-api", "127.0.0.3"}, 14, false},
	} {
		dir := t.TempDir()
		code, _, stderr := runTool(t, newTool(), append([]string{"init", "-data", dir, "-version", "v2.0.2"}, tc.args...)...)
		require.Equal(t, 0, code, stderr)
		p, err := soak.LoadPlan(dir)
		require.NoError(t, err)
		require.Len(t, p.Streams, tc.streams, tc.args)
		require.Equal(t, tc.nvenc, p.NVENC)
		r, _ := soak.RunByID(tc.args[1])
		for _, name := range r.Without {
			require.NotContains(t, p.Streams, name)
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-run", "everything"}, "-run"},
		{[]string{"-run", "protocols", "-nvenc"}, "-nvenc"},
	} {
		dir := filepath.Join(t.TempDir(), "none")
		code, _, stderr := runTool(t, newTool(), append([]string{"init", "-data", dir, "-version", "v2.0.2"}, tc.args...)...)
		require.Equal(t, 2, code)
		require.Contains(t, stderr, tc.want)
		require.NotContains(t, stderr, "everything")
		require.NoDirExists(t, dir)
	}
	code, _, stderr := runTool(t, newTool(), "init", "-data", t.TempDir(), "-version", "v2.0.2", "-api", "0.0.0.0")
	require.Equal(t, 1, code)
	require.NotContains(t, stderr, "0.0.0.0")
}

// The root scripts read what init and release wrote, with their own readers.
func TestScriptsReadInitFiles(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	dir := coData(t, func(p *soak.Plan) { p.Archive, p.ArchiveSHA256 = "open-streamer-v2.0.2-linux-amd64.tar.gz", sum })
	lib, err := filepath.Abs(filepath.Join("..", "..", "scripts", "soak", "lib.sh"))
	require.NoError(t, err)
	out, err := exec.CommandContext(t.Context(), "sh", "-eu", "-c", `. "$1"
read_plan "$2"
check_plan
scan_list_ok "$2/scan.list"
printf '%s\n' "$plan_version" "$plan_nvenc" "$plan_archive" "$plan_sha256" "$plan_api"`, "sh", lib, dir).CombinedOutput()
	require.NoError(t, err, string(out))
	require.Equal(t, "v2.0.2\n1\nopen-streamer-v2.0.2-linux-amd64.tar.gz\n"+sum+"\n127.0.0.1:28081\n", string(out))
}

func TestRunRefusesWrongVersion(t *testing.T) {
	api := soaktest.NewAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/version": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"version":"v2.0.1"}`) },
	})
	dir := coData(t, func(p *soak.Plan) { p.Ports.API = coPort(t, api) })
	tl := newTool()
	tl.docker = "/nonexistent" // nothing is started
	tl.exec = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("not here") }
	code, stdout, stderr := runTool(t, tl, "run", "-data", dir)
	require.Equal(t, 1, code)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "version")
	require.NotContains(t, stderr, dir)
	require.NoDirExists(t, filepath.Join(dir, "ledger"), "nothing is on record")
}

func TestRunRefusesChangedBounds(t *testing.T) {
	dir := coData(t, nil)
	coLedger(t, dir, time.Now().UTC(), 0)
	require.NoError(t, soak.AppendMark(dir, coGuard(t, dir), soak.Mark{Kind: "clock-start", At: time.Now().UTC(), BoundsHash: strings.Repeat("0", 64)}))
	code, _, stderr := runTool(t, newTool(), "run", "-data", dir)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "bounds")
	require.Len(t, coMarks(t, dir), 2)
}

// What run gives Orchestrate, and the exit code that comes of its end.
func TestRunExitCodes(t *testing.T) {
	dir := coData(t, nil)
	s, err := soak.LoadSecrets(dir)
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		err  error
		code int
		want string
	}{
		{"the end of the run", nil, 0, ""},
		{"no heartbeat", control.ErrWatchdog, 3, "ossoak: soak: no heartbeat for 6 sample periods\n"},
		{"a refusal", errors.New("soak: run: no"), 1, "ossoak: soak: run: no\n"},
		{"an error that holds a secret", errors.New("soak: " + s.HookSecret), 1, "guard: a log line was refused\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tl := newTool()
			var got control.Deps
			fresh := false
			tl.orchestrate = func(_ context.Context, data string, newRun bool, d control.Deps) error {
				require.Equal(t, dir, data)
				fresh, got = newRun, d
				return tc.err
			}
			code, stdout, stderr := runTool(t, tl, "run", "-data", dir, "-new-run", "-rehearse", "-unit", "server", "-user-unit")
			require.Equal(t, tc.code, code)
			require.Empty(t, stdout)
			require.Equal(t, tc.want, stderr)
			require.True(t, fresh)
			require.NotNil(t, got.Runner)
			require.NotNil(t, got.Exec)
			require.NotNil(t, got.HTTP.Transport.(*http.Transport).TLSClientConfig.RootCAs)
			got.Runner, got.Exec, got.HTTP = nil, nil, nil
			require.Equal(t, control.Deps{
				Docker: "docker", Unit: "server", UserUnit: true, DiskPath: soak.InstallLayout().StateDir, Speed: 1, Rehearse: true,
			}, got)
		})
	}
	hits := 0
	_, err = soak.ScanLedger(dir, soak.Position{}, func(_ soak.Position, r soak.Record) error {
		if r.Guard != nil && r.Guard.Record == "log" {
			hits++
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 1, hits)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls", "ca.pem"), nil, 0o600))
	code, _, stderr := runTool(t, newTool(), "run", "-data", dir)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "no certificate")
	require.NoError(t, os.Remove(filepath.Join(dir, "tls", "ca.pem")))
	code, _, stderr = runTool(t, newTool(), "run", "-data", dir)
	require.Equal(t, 1, code)
	require.NotContains(t, stderr, dir)
}

func TestMarkKinds(t *testing.T) {
	dir := coData(t, nil)
	code, _, stderr := runTool(t, newTool(), "mark", "-data", dir, "-kind", "clock-start")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "no run has started")

	coLedger(t, dir, time.Now().UTC(), 0)
	for _, args := range [][]string{{"clock-start"}, {"stop-clock", "-again"}, {"planned-restart"}} {
		code, stdout, stderr := runTool(t, newTool(), append([]string{"mark", "-data", dir, "-kind"}, args...)...)
		require.Equal(t, 0, code, stderr)
		require.Empty(t, stdout+stderr)
	}
	marks := coMarks(t, dir)[1:]
	require.Len(t, marks, 3)
	require.Equal(t, soak.BoundsHash(), marks[0].BoundsHash)
	require.Empty(t, marks[1].BoundsHash)
	require.WithinDuration(t, time.Now(), marks[2].At, time.Minute)

	for _, kind := range []string{"run-start", "resume", "grade", "private"} {
		code, _, stderr := runTool(t, newTool(), "mark", "-data", dir, "-kind", kind)
		require.Equal(t, 2, code)
		require.Contains(t, stderr, "-kind")
		require.NotContains(t, stderr, "private")
	}
	require.Len(t, coMarks(t, dir), 4)
}

// A mark cannot be taken back, so one that takes counted hours away is
// refused until it is asked for by name.
func TestMarkKeepsCountedHours(t *testing.T) {
	dir := coData(t, nil)
	begin := time.Now().UTC().Add(-4 * time.Hour)
	coLedger(t, dir, begin, time.Hour)
	mark := func(args ...string) (int, string) {
		code, stdout, stderr := runTool(t, newTool(), append([]string{"mark", "-data", dir, "-kind"}, args...)...)
		require.Empty(t, stdout)
		return code, stderr
	}
	refused := func(want string, args ...string) {
		t.Helper()
		n := len(coMarks(t, dir))
		code, stderr := mark(args...)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, want)
		require.Contains(t, stderr, "-again")
		require.Len(t, coMarks(t, dir), n)
	}
	written := func(args ...string) {
		t.Helper()
		n := len(coMarks(t, dir))
		code, stderr := mark(args...)
		require.Equal(t, 0, code, stderr)
		require.Empty(t, stderr)
		require.Len(t, coMarks(t, dir), n+1)
	}

	require.NoError(t, soak.AppendMark(dir, coGuard(t, dir), soak.Mark{Kind: "clock-start", At: begin.Add(time.Hour), BoundsHash: soak.BoundsHash()}))
	coBeats(t, dir, begin, time.Hour, 3*time.Hour)
	refused("the 2.0 hours", "clock-start")
	refused("the 2.0 hours", "stop-clock")
	started := 0
	newRun := func(args ...string) (int, string) {
		tl := newTool()
		tl.orchestrate = func(context.Context, string, bool, control.Deps) error { started++; return nil }
		code, _, stderr := runTool(t, tl, append([]string{"run", "-data", dir, "-new-run"}, args...)...)
		return code, stderr
	}
	code, stderr := newRun()
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "the 2.0 hours")
	require.Contains(t, stderr, "-again")
	require.Zero(t, started)
	code, _ = newRun("-again")
	require.Zero(t, code)
	require.Equal(t, 1, started)
	written("planned-restart")

	// A finding stopped the clock. A grade could still start it again as if
	// it had never stopped, and a stop-clock says that it is confirmed.
	l, err := soak.OpenLedger(dir, coGuard(t, dir), nil)
	require.NoError(t, err)
	for i := range 12 * 6 { // past the end of the planned restart's window
		at := 3*time.Hour + time.Duration(i+1)*soak.SampleEvery
		require.NoError(t, l.Write(soak.Record{Kind: "sample", Sample: &soak.Sample{At: begin.Add(at), Mono: int64(at), Boot: "0a0b0c0d", APIErr: "timeout", NVENC: -1}}))
	}
	require.NoError(t, l.Close())
	refused("hours", "clock-start")
	written("stop-clock")
	code, _ = newRun()
	require.Zero(t, code, "the clock was ended by name")
	require.Equal(t, 2, started)

	// Now nothing is left to lose, so the clock starts again.
	written("clock-start")
	refused("the 0.0 hours", "clock-start")
	written("clock-start", "-again")
	written("stop-clock", "-again")
}

func TestGradeNeedsReason(t *testing.T) {
	dir := coData(t, nil)
	coLedger(t, dir, time.Now().UTC(), 0)
	const id = "stall.out-srt.20261215T03"
	good := map[string]string{"-finding": id, "-severity": "none", "-reason": "host-starved"}
	run := func(change map[string]string) (int, string) {
		args := []string{"grade", "-data", dir}
		for _, name := range []string{"-finding", "-severity", "-reason"} {
			v, ok := change[name]
			if !ok {
				v = good[name]
			}
			if v != "" {
				args = append(args, name, v)
			}
		}
		code, _, stderr := runTool(t, newTool(), args...)
		return code, stderr
	}
	for flagName, values := range map[string][]string{
		"-reason": {"", "private"}, "-severity": {"", "S4"}, "-finding": {"", "private", "private.out-srt.20261215T03", "stall.out-srt.today"},
	} {
		for _, v := range values {
			code, stderr := run(map[string]string{flagName: v})
			require.Equal(t, 2, code, "%s %q", flagName, v)
			require.Contains(t, stderr, flagName)
			require.NotContains(t, stderr, "private")
		}
	}
	require.Len(t, coMarks(t, dir), 1)
	code, stderr := run(nil)
	require.Equal(t, 0, code, stderr)
	m := coMarks(t, dir)[1]
	require.EqualValues(t, "grade", m.Kind)
	require.Equal(t, []string{id, "host-starved"}, []string{m.Finding, m.Reason})
	require.Equal(t, soak.SeverityNone, m.Severity)
	code, stderr = run(map[string]string{"-finding": id + ".cal", "-severity": "S3", "-reason": "by-design"})
	require.Equal(t, 0, code, stderr)
}

func TestReportExitCodes(t *testing.T) {
	dir := coData(t, nil)
	begin := time.Now().UTC().Truncate(time.Minute)
	coLedger(t, dir, begin, 10*time.Minute)
	code, stdout, stderr := runTool(t, newTool(), "report", "-data", dir)
	require.Equal(t, 0, code, stderr)
	kept, err := os.ReadFile(filepath.Join(dir, "reports", "now.md"))
	require.NoError(t, err)
	require.Equal(t, stdout, string(kept))
	require.NotEmpty(t, stdout)

	// A server that does not answer after the clock-start is an S1.
	require.NoError(t, soak.AppendMark(dir, coGuard(t, dir), soak.Mark{Kind: "clock-start", At: begin.Add(10 * time.Minute), BoundsHash: soak.BoundsHash()}))
	l, err := soak.OpenLedger(dir, coGuard(t, dir), nil)
	require.NoError(t, err)
	for i := range 30 {
		at := 10*time.Minute + time.Duration(i+1)*soak.SampleEvery
		require.NoError(t, l.Write(soak.Record{Kind: "sample", Sample: &soak.Sample{At: begin.Add(at), Mono: int64(at), Boot: "0a0b0c0d", APIErr: "timeout", NVENC: -1}}))
	}
	require.NoError(t, l.Close())
	code, stdout, stderr = runTool(t, newTool(), "report", "-data", dir, "-day", "1")
	require.Equal(t, 1, code, stderr)
	require.Contains(t, stdout, "api-down")
	info, err := os.Stat(filepath.Join(dir, "reports", "day-1.md"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	code, _, stderr = runTool(t, newTool(), "report", "-data", dir, "-day", "2")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "that day")
	code, _, stderr = runTool(t, newTool(), "report", "-data", dir, "-day", "-7")
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "-day")

	hour := time.Hour
	started := time.Unix(1, 0)
	for _, tc := range []struct {
		c    soak.Clock
		want int
	}{
		{soak.Clock{Counted: 30 * hour}, 0},
		{soak.Clock{Start: started}, 1},
		{soak.Clock{Start: started, Counted: 25 * hour}, 1},
		{soak.Clock{Start: started, Counted: 26 * hour}, 2},
		{soak.Clock{Start: started, Counted: 48 * hour}, 2},
	} {
		require.Equal(t, tc.want, runningDay(tc.c), tc.c.Counted)
	}
}

// The day that report shows without -day is the last one that the report
// itself has: both join a day of under 2 hours to the one before.
func TestReportRunningDay(t *testing.T) {
	dir := coData(t, nil)
	begin := time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Hour)
	coLedger(t, dir, begin, time.Minute)
	last := func() int {
		j, err := judged(dir)
		require.NoError(t, err)
		has := func(day int) bool { // the column Day of a row
			text, _ := soak.DailyReport(j, day)
			for line := range strings.Lines(string(text)) {
				if cells := strings.Split(line, "|"); len(cells) > 5 && strings.TrimSpace(cells[1]) == "out-hls-ts" && strings.Contains(cells[4], " of ") {
					return strings.TrimSpace(cells[5]) != "-"
				}
			}
			t.Fatal("the report has no such row")
			return false
		}
		n := 0
		for has(n + 1) {
			n++
		}
		require.Equal(t, n, runningDay(j.Clock()), j.Clock().Counted)
		return n
	}
	require.Zero(t, last())
	require.NoError(t, soak.AppendMark(dir, coGuard(t, dir), soak.Mark{Kind: "clock-start", At: begin.Add(time.Minute), BoundsHash: soak.BoundsHash()}))
	coBeats(t, dir, begin, time.Minute, 26*time.Hour)
	require.Equal(t, 1, last())
	coBeats(t, dir, begin, 26*time.Hour, 26*time.Hour+2*time.Minute)
	require.Equal(t, 2, last())
}

// coMeasured is what uninstall.sh --measure prints of a sound server.
func coMeasured(at time.Time) string {
	return fmt.Sprintf("measured-at %d\ndvr-bytes 0\nstate-other-bytes 4096\nwebhook-file-bytes 10\nwebhook-file-limit 4194304\nsecret-files 0\nsecret-journal-lines 0\n", at.Unix())
}

// The verdict's stages, over what a judge says at each step of the epilogue.
func TestVerdictStages(t *testing.T) {
	dir := coData(t, nil)
	text := func(v soak.Verdict) []byte {
		word := "FAIL\n"
		if v.Pass {
			word = "PASS\n"
		}
		return []byte(word + strings.Join(slices.Concat(v.Reasons, v.Pending), "\n") + "\n")
	}
	tl := newTool()
	var says func(u *soak.Uninstall) soak.Verdict
	tl.judge = func(data string, u *soak.Uninstall) (soak.Verdict, []byte, error) {
		require.Equal(t, dir, data)
		v := says(u)
		v.Pass = len(v.Reasons)+len(v.Pending) == 0
		return v, text(v), nil
	}
	codes := func() (string, []int) {
		t.Helper()
		stages := [][]string{{"-stage", "before-restart"}, {"-stage", "before-uninstall"}, nil}
		out := make([]int, 0, len(stages))
		var last string
		for _, args := range stages {
			code, stdout, stderr := runTool(t, tl, append([]string{"verdict", "-data", dir}, args...)...)
			require.Empty(t, stderr)
			out, last = append(out, code), stdout
		}
		return last, out
	}

	says = func(*soak.Uninstall) soak.Verdict { return soak.Verdict{Pending: soak.EpilogueConditions()} }
	out, got := codes()
	require.Equal(t, []int{0, 1, 1}, got)
	for _, id := range soak.EpilogueConditions() {
		require.Contains(t, strings.Split(out, "\n"), id)
	}
	says = func(*soak.Uninstall) soak.Verdict {
		return soak.Verdict{Reasons: []string{"child-span:abr-nv"}, Pending: soak.EpilogueConditions()}
	}
	out, got = codes()
	require.Equal(t, []int{1, 1, 1}, got)
	require.Contains(t, out, "child-span:abr-nv\n")
	says = func(u *soak.Uninstall) soak.Verdict {
		if u == nil {
			return soak.Verdict{Pending: soak.UninstallConditions()}
		}
		return soak.Verdict{}
	}
	_, got = codes()
	require.Equal(t, []int{0, 0, 1}, got)
	file := filepath.Join(dir, "uninstall.txt")
	require.NoError(t, os.WriteFile(file, []byte(coMeasured(time.Now())), 0o600))
	out, got = codes()
	require.Equal(t, []int{0, 0, 0}, got)
	require.True(t, strings.HasPrefix(out, "PASS\n"))

	// A measure without a key is refused, and its values are not shown.
	require.NoError(t, os.WriteFile(file, []byte(strings.Replace(coMeasured(time.Now()), "dvr-bytes 0\n", "", 1)), 0o600))
	code, _, stderr := runTool(t, tl, "verdict", "-data", dir)
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "dvr-bytes")
	require.NotContains(t, stderr, "4096")
	code, _, stderr = runTool(t, tl, "verdict", "-data", dir, "-stage", "private")
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "-stage")
	require.NotContains(t, stderr, "private")
}

// A run whose secrets were deleted after its end is still read, with the
// real judge.
func TestVerdictReadsFinishedRun(t *testing.T) {
	dir := coData(t, nil)
	begin := time.Now().UTC().Truncate(time.Minute)
	coLedger(t, dir, begin, 5*time.Hour)
	for _, name := range []string{"secrets.json", "scan.list", "openstreamer.yaml", "mediamtx.yml"} {
		require.NoError(t, os.Remove(filepath.Join(dir, name)))
	}
	code, _, stderr := runTool(t, newTool(), "report", "-data", dir)
	require.NotEqual(t, 2, code)
	require.Empty(t, stderr)

	lines := func() []string {
		t.Helper()
		code, stdout, stderr := runTool(t, newTool(), "verdict", "-data", dir)
		require.Equal(t, 1, code)
		require.Empty(t, stderr)
		return strings.Split(stdout, "\n")
	}
	out := lines()
	require.Equal(t, "FAIL", out[0])
	require.Subset(t, out, append(soak.EpilogueConditions(), "clock", "uptime"))

	// A fresh measure brings its three conditions, a stale one does not.
	file := filepath.Join(dir, "uninstall.txt")
	require.NoError(t, os.WriteFile(file, []byte(coMeasured(begin.Add(5*time.Hour))), 0o600))
	out = lines()
	for _, id := range soak.UninstallConditions() {
		require.NotContains(t, out, id)
	}
	require.NoError(t, os.WriteFile(file, []byte(coMeasured(begin.Add(time.Hour))), 0o600))
	require.Subset(t, lines(), soak.UninstallConditions())
}

func TestProfileWritesFiles(t *testing.T) {
	refuse := false
	api := soaktest.NewAPI(t, map[string]http.HandlerFunc{
		"GET /debug/pprof/": func(w http.ResponseWriter, r *http.Request) {
			if refuse {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, "body of "+r.URL.Path)
		},
	})
	dir := coData(t, func(p *soak.Plan) { p.Ports.API = coPort(t, api) })
	profiles := filepath.Join(dir, "profiles")

	refuse = true
	code, stdout, stderr := runTool(t, newTool(), "profile", "-data", dir)
	require.Equal(t, 1, code)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "403")
	require.NoDirExists(t, profiles)

	refuse = false
	before := len(api.Requests())
	code, stdout, stderr = runTool(t, newTool(), "profile", "-data", dir)
	require.Equal(t, 0, code, stderr)
	names := strings.Fields(stdout)
	require.Len(t, names, 2)
	require.Regexp(t, `^heap-[0-9]{8}T[0-9]{6}Z\.pb\.gz$`, names[0])
	require.Regexp(t, `^goroutine-[0-9]{8}T[0-9]{6}Z\.txt$`, names[1])
	info, err := os.Stat(profiles)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	for i, want := range []string{"body of /debug/pprof/heap", "body of /debug/pprof/goroutine"} {
		b, err := os.ReadFile(filepath.Join(profiles, names[i]))
		require.NoError(t, err)
		require.Equal(t, want, string(b))
		info, err := os.Stat(filepath.Join(profiles, names[i]))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	sent := api.Requests()[before:]
	require.Len(t, sent, 2)
	require.Empty(t, sent[0].Query)
	require.Equal(t, url.Values{"debug": {"2"}}, sent[1].Query)
	for _, r := range sent {
		require.Equal(t, soaktest.Editor.Name, r.User)
	}
	require.Eventually(t, func() bool { return api.OpenConns() == 0 }, 10*time.Second, 10*time.Millisecond)

	api.Listener.Close()
	code, _, stderr = runTool(t, newTool(), "profile", "-data", dir)
	require.Equal(t, 1, code)
	require.Equal(t, "ossoak: profile: the server did not answer: refused\n", stderr)
}

func TestStop(t *testing.T) {
	docker := filepath.Join(t.TempDir(), "docker")
	require.NoError(t, os.WriteFile(docker, []byte(`#!/bin/sh
case $1 in
ps) [ -e "$0.gone" ] || echo 'osv2-soak-src-rtmp 0011223344556677 running' ;;
rm) echo "$*" >"$0.gone" ;;
esac
`), 0o700)) //nolint:gosec // a program
	tl := newTool()
	tl.docker = docker
	code, stdout, stderr := runTool(t, tl, "stop")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, "0\n", stdout)
	b, err := os.ReadFile(docker + ".gone")
	require.NoError(t, err)
	require.Equal(t, "rm -f osv2-soak-src-rtmp\n", string(b))

	tl.docker = "/nonexistent/docker"
	code, _, stderr = runTool(t, tl, "stop")
	require.Equal(t, 1, code)
	require.NotContains(t, stderr, "nonexistent")
}
