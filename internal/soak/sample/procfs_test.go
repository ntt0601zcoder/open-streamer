package sample_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

func TestReadProcUnreadableFDs(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every directory")
	}
	root := procTree(t, nil)
	fd := filepath.Join(root, "1000", "fd")
	require.NoError(t, os.Chmod(fd, 0))
	t.Cleanup(func() { _ = os.Chmod(fd, 0o700) })
	got, err := sample.ReadProc(root, 1000)
	require.NoError(t, err)
	require.Equal(t, -1, got.FDs)
	require.Equal(t, 64, got.FDSize)
	require.InDelta(t, 20, got.CPU, 0)
}

func TestReadProcRefused(t *testing.T) {
	status, err := os.ReadFile(filepath.Join("testdata", "proc", "1000", "status"))
	require.NoError(t, err)
	stat, err := os.ReadFile(filepath.Join("testdata", "proc", "1000", "stat"))
	require.NoError(t, err)
	for name, c := range map[string]struct {
		files map[string]string
		pid   int
		want  string
	}{
		"no such process": {nil, 99, "unreadable"},
		"PID 0":           {map[string]string{"0/stat": string(stat), "0/status": string(status)}, 0, "unreadable"},
		"no status":       {map[string]string{"77/stat": string(stat)}, 77, "unreadable"},
		"cut stat":        {map[string]string{"1000/stat": "1000 (openstreamer) S 1"}, 1000, "parse"},
		"no comm":         {map[string]string{"1000/stat": "1000"}, 1000, "parse"},
		"stat of words":   {map[string]string{"1000/stat": "1000 (x) S" + strings.Repeat(" x", 30)}, 1000, "parse"},
		"bad status":      {map[string]string{"1000/status": strings.Replace(string(status), "204800", "many", 1)}, 1000, "parse"},
		// A process that ended and was not waited for has no memory lines.
		"a zombie": {map[string]string{"1000/status": "Name:\topenstreamer\nThreads:\t1\n"}, 1000, "unreadable"},
	} {
		root := procTree(t, c.files)
		got, err := sample.ReadProc(root, c.pid)
		require.Error(t, err, name)
		require.Equal(t, c.want, sample.Category(err), name)
		require.Zero(t, got, name)
		require.NotContains(t, err.Error(), root, name)
	}
}

// TestTakeProcErr sets the category when the server's process, or a file of
// the host, cannot be read.
func TestTakeProcErr(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	take := func(files map[string]string, systemctl string) (string, int, int) {
		o := fixtureOptions(api.URL, 5*time.Second)
		o.Proc = procTree(t, files)
		o.Exec = (&fakeExec{prints: map[string]string{"systemctl": systemctl}}).run
		got := sample.New(o).Take(context.Background(), time.Now())
		return got.ProcErr, got.Server.PID, got.NRestarts
	}
	const up = "NRestarts=3\nMainPID=1000\n"
	for name, c := range map[string]struct {
		files     map[string]string
		systemctl string
		word      string
		pid, n    int
	}{
		"read":              {nil, up, "", 1000, 3},
		"the unit is down":  {nil, "MainPID=0\nNRestarts=4\n", "unreadable", 0, 4},
		"not systemctl's":   {nil, "none\n", "parse", 0, 0},
		"a PID of no one":   {nil, "MainPID=98\nNRestarts=0\n", "unreadable", 0, 0},
		"no memory line":    {map[string]string{"meminfo": "MemTotal: 5 kB\n"}, up, "parse", 1000, 3},
		"memory in words":   {map[string]string{"meminfo": "MemAvailable: x kB\n"}, up, "parse", 1000, 3},
		"no CPU line":       {map[string]string{"stat": "intr 5\n"}, up, "parse", 1000, 3},
		"CPU in words":      {map[string]string{"stat": "cpu 1 2 3 x 5 6 7 8\n"}, up, "parse", 1000, 3},
		"no load":           {map[string]string{"loadavg": ""}, up, "parse", 1000, 3},
		"no boot ID":        {map[string]string{"sys/kernel/random/boot_id": "x\n"}, up, "parse", 1000, 3},
		"a child half read": {map[string]string{"4242/status": "Name:\tostranscoder\n", "4243/stat": "x"}, up, "", 1000, 3},
	} {
		word, pid, n := take(c.files, c.systemctl)
		require.Equal(t, c.word, word, name)
		require.Equal(t, c.pid, pid, name)
		require.Equal(t, c.n, n, name)
	}

	// The file system whose free space counts.
	o := fixtureOptions(api.URL, 5*time.Second)
	o.DiskPath = filepath.Join("no", "such")
	got := sample.New(o).Take(context.Background(), time.Now())
	require.Equal(t, "unreadable", got.ProcErr)
	require.Zero(t, got.DiskFree)
	require.Equal(t, 1000, got.Server.PID)
}
