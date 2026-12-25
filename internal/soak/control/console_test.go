package control

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// caTab tails a file every millisecond.
type caTab struct {
	t    *testing.T
	path string
	recs soaktest.Recorder[soak.Record]
}

func caNewTab(t *testing.T, before string) *caTab {
	t.Helper()
	x := &caTab{t: t, path: filepath.Join(t.TempDir(), "console", "console-tab.jsonl")}
	if before != "" {
		x.write(before)
	}
	tail := consoleTail{path: x.path}
	require.Empty(t, tail.next(), "what is there at the start is an earlier process's")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- tail.run(ctx, time.Millisecond, x.recs.Record) }()
	t.Cleanup(func() {
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
	return x
}

func (x *caTab) write(text string) {
	x.t.Helper()
	require.NoError(x.t, os.MkdirAll(filepath.Dir(x.path), 0o700))
	f, err := os.OpenFile(x.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(x.t, err)
	_, err = f.WriteString(text)
	require.NoError(x.t, err)
	require.NoError(x.t, f.Close())
}

// tabs waits for n records.
func (x *caTab) tabs(n int) []soak.ConsoleTab {
	x.t.Helper()
	require.Eventually(x.t, func() bool { return len(x.recs.All()) >= n }, 10*time.Second, time.Millisecond)
	recs := x.recs.All()
	out := make([]soak.ConsoleTab, 0, len(recs))
	for _, r := range recs {
		require.Equal(x.t, "console", r.Kind)
		out = append(out, *r.Console)
	}
	require.Len(x.t, out, n)
	return out
}

const (
	caTabGood = `{"at":"2026-12-20T00:00:00.000Z","ok":true,"err":"","heap":31457280,"nodes":2048,"cards":4,"reconnects":1}` + "\n"
	caTabBad  = `{"at":"2026-12-20T00:10:00.000Z","ok":false,"err":"no-dashboard","heap":0,"nodes":0,"cards":0,"reconnects":1}` + "\n"
	caTabStop = `{"at":"2026-12-20T00:15:00.000Z","ok":true,"err":"stopped"}` + "\n"
)

func TestTailConsole(t *testing.T) {
	x := caNewTab(t, "")
	time.Sleep(5 * time.Millisecond) // it waits for the file
	x.write(caTabGood + caTabBad[:30])
	good := soak.ConsoleTab{At: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), OK: true, Heap: 31457280, Nodes: 2048, Cards: 4, Reconnects: 1}
	require.Equal(t, good, x.tabs(1)[0])
	time.Sleep(5 * time.Millisecond)
	x.tabs(1) // the partial line waits for its end
	x.write(caTabBad[30:])
	require.Equal(t, soak.ConsoleTab{At: good.At.Add(10 * time.Minute), Err: "no-dashboard", Reconnects: 1}, x.tabs(2)[1])
	x.write(caTabStop)
	require.Equal(t, soak.ConsoleTab{At: good.At.Add(15 * time.Minute), OK: true, Err: "stopped"}, x.tabs(3)[2])
}

func TestTailConsoleGoesOn(t *testing.T) {
	// A restart of ossoak: the lines before it are in the ledger already.
	x := caNewTab(t, caTabGood+caTabBad[:30])
	x.write(caTabBad[30:])
	require.Equal(t, "no-dashboard", x.tabs(1)[0].Err)
	// The file is moved aside, and a new one is read from its first line,
	// also one that is there before the next look.
	require.NoError(t, os.Rename(x.path, x.path+".old"))
	x.write(caTabGood)
	require.True(t, x.tabs(2)[1].OK)
	// So is one that was emptied.
	require.NoError(t, os.WriteFile(x.path, nil, 0o600))
	time.Sleep(20 * time.Millisecond)
	x.write(caTabStop)
	require.Equal(t, "stopped", x.tabs(3)[2].Err)
}

// A new file may be longer than what was read of the old one, and the tail
// may not look while there is none: only the file's identity tells then.
func TestTailConsoleLongerFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console-tab.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(caTabGood), 0o600))
	tail := consoleTail{path: path}
	require.Empty(t, tail.next())
	require.NoError(t, os.Rename(path, path+".old"))
	require.NoError(t, os.WriteFile(path, []byte(caTabBad+caTabStop+caTabGood), 0o600))
	lines := tail.next()
	require.Len(t, lines, 3)
	require.Equal(t, caTabBad, string(lines[0])+"\n")
}

func TestTailConsoleOddLines(t *testing.T) {
	x := caNewTab(t, "")
	x.write("\n" + `{"at":"2026-12-20T00:00` + caTabGood + // cut by a reboot
		`{"at":"2026-12-20T00:00:00Z","ok":false,"err":"at /home/x/tab.ts","heap":-1,"nodes":1.5,"cards":2.0}` + "\n" + `{"ok":true}` + "\n")
	tabs := x.tabs(1)
	require.Equal(t, soak.ConsoleTab{At: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), Err: "other", Nodes: 1, Cards: 2}, tabs[0])
}

func TestTailConsoleRuns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, TailConsole(ctx, filepath.Join(t.TempDir(), "none"), nil), context.DeadlineExceeded)
	for _, w := range consoleErrs {
		if w != "" {
			require.Contains(t, soak.Words(), w)
		}
	}
}
