package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// fileLines returns the lines of path, without their "\n".
func fileLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	s := strings.TrimSuffix(string(b), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// strs returns bodies as strings.
func strs(bodies [][]byte) []string {
	out := make([]string, len(bodies))
	for i, b := range bodies {
		out[i] = string(b)
	}
	return out
}

// paddedBody is a JSON body of exactly size bytes.
func paddedBody(t *testing.T, n, size int) []byte {
	t.Helper()
	head := fmt.Sprintf(`{"n":%d,"pad":"`, n)
	pad := size - len(head) - 2
	require.Positive(t, pad)
	return []byte(head + strings.Repeat("x", pad) + `"}`)
}

// handBody hands body as one event to s.
func handBody(t *testing.T, s *Service, seq int, body []byte) {
	t.Helper()
	ev, _ := mkEvent(t, uint64(seq), events.InputFailed.Type(), "cam")
	s.Handle(ev, body)
}

// deliverErr runs one direct delivery and returns its failure, or nil.
func deliverErr(t *testing.T, k *fileSink, batch ...[]byte) *failure {
	t.Helper()
	err := k.deliver(context.Background(), batch)
	if err == nil {
		return nil
	}
	var f *failure
	require.ErrorAs(t, err, &f)
	assert.Equal(t, ReasonFile, f.reason)
	assert.False(t, f.permanent)
	return f
}

// symlink makes a symlink or skips the test where it cannot.
func symlink(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
}

// newFileService is newTestService whose workers are stopped, and waited
// for, before the test's directories are removed: a retry racing the
// removal would create files in them again.
func newFileService(t *testing.T, opt Options) (*Service, *fakeAfter) {
	t.Helper()
	s, fa := newTestService(t, opt)
	t.Cleanup(func() {
		s.mu.Lock()
		dones := make([]chan struct{}, 0, len(s.workers))
		for _, w := range s.workers {
			dones = append(dones, w.done)
		}
		s.mu.Unlock()
		s.Apply(Config{})
		for _, d := range dones {
			select {
			case <-d:
			case <-time.After(waitFor):
				t.Error("a file worker did not stop")
			}
		}
	})
	return s, fa
}

func TestFileDelivery(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sub", "events.jsonl")
	s, _ := newFileService(t, Options{})
	s.Apply(Config{FileRoot: root, Targets: []Target{{Name: "f", File: path}}})
	bodies := handleN(t, s, 1, 3)
	waitMetric(t, s, 3, "openstreamer_webhook_delivered_total", "target", "f")
	assert.Equal(t, strs(bodies), fileLines(t, path))
	assertMode(t, filepath.Join(root, "sub"), 0o750)
	assertMode(t, path, 0o640)
	st := statusOf(t, s, "f")
	assert.Equal(t, "file", st.Kind)
	assert.Equal(t, "sub/events.jsonl", st.Target)
	assert.Empty(t, st.LastError)

	t.Run("a second service appends to the same file", func(t *testing.T) {
		s2, _ := newFileService(t, Options{})
		s2.Apply(Config{FileRoot: root, Targets: []Target{{Name: "g", File: path}}})
		const n = 200
		var wg sync.WaitGroup
		var mu sync.Mutex
		want := map[string]int{}
		for _, b := range bodies {
			want[string(b)] = 1
		}
		for i, sv := range []*Service{s, s2} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := range n {
					ev, body := mkEvent(t, uint64(1000*(i+1)+k), events.InputFailed.Type(), "cam")
					mu.Lock()
					want[string(body)]++
					mu.Unlock()
					sv.Handle(ev, body)
				}
			}()
		}
		wg.Wait()
		waitMetric(t, s, 3+n, "openstreamer_webhook_delivered_total", "target", "f")
		waitMetric(t, s2, n, "openstreamer_webhook_delivered_total", "target", "g")
		got := map[string]int{}
		for _, line := range fileLines(t, path) {
			if line == "" {
				// One writer's cut-line check can see the other's write
				// half done and end it again: a blank line, never a cut one.
				continue
			}
			require.True(t, json.Valid([]byte(line)), "a whole line: %q", line)
			got[line]++
		}
		assert.Equal(t, want, got)
	})
}

func TestFileRotate(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "events.jsonl")
	s, _ := newFileService(t, Options{})
	s.Apply(Config{FileRoot: root, Targets: []Target{{Name: "f", File: path, MaxBytes: 300, Keep: 2}}})
	var bodies []string
	for i := 1; i <= 10; i++ {
		b := paddedBody(t, i, 99) // a line of 100 bytes
		bodies = append(bodies, string(b))
		handBody(t, s, i, b)
		waitMetric(t, s, float64(i), "openstreamer_webhook_delivered_total", "target", "f")
	}
	assert.Zero(t, statusOf(t, s, "f").Failures, "a missing .1 or .2 is no error")
	assert.Equal(t, bodies[9:10], fileLines(t, path), "the newest in the live file")
	assert.Equal(t, bodies[6:9], fileLines(t, path+".1"))
	assert.Equal(t, bodies[3:6], fileLines(t, path+".2"))
	assert.NoFileExists(t, path+".3")
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Len(t, entries, 3)

	t.Run("a batch above max_bytes is written whole into a new file", func(t *testing.T) {
		k := newFileSink(root, path, 300, 2, nil)
		big := [][]byte{paddedBody(t, 11, 199), paddedBody(t, 12, 199)}
		require.Nil(t, deliverErr(t, k, big...))
		assert.Equal(t, strs(big), fileLines(t, path))
		assert.Equal(t, bodies[9:10], fileLines(t, path+".1"))
		assert.Equal(t, bodies[6:9], fileLines(t, path+".2"))
	})
	t.Run("no rotation at max_bytes 0", func(t *testing.T) {
		p := filepath.Join(root, "n", "x.jsonl")
		k := newFileSink(root, p, 0, 2, nil)
		for i := range 5 {
			require.Nil(t, deliverErr(t, k, paddedBody(t, i, 99)))
		}
		assert.Len(t, fileLines(t, p), 5)
		assert.NoFileExists(t, p+".1")
	})
}

func TestFileExternalRotation(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "events.jsonl")
	s, _ := newFileService(t, Options{})
	s.Apply(Config{FileRoot: root, Targets: []Target{{Name: "f", File: path}}})
	first := handleN(t, s, 1, 2)
	waitMetric(t, s, 2, "openstreamer_webhook_delivered_total", "target", "f")
	require.NoError(t, os.Rename(path, path+".old"))
	second := handleN(t, s, 3, 2)
	waitMetric(t, s, 4, "openstreamer_webhook_delivered_total", "target", "f")
	assert.Equal(t, strs(second), fileLines(t, path))
	assert.Equal(t, strs(first), fileLines(t, path+".old"))
}

func TestFileOutsideRoot(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	path := filepath.Join(other, "x.jsonl")
	for _, tc := range []struct{ name, root string }{
		{"a file_root not yet in force", root},
		{"a server started with no file_root", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fa := newFileService(t, Options{})
			s.Apply(Config{FileRoot: tc.root, Targets: []Target{{Name: "f", File: path}}})
			handleN(t, s, 1, 2)
			fa.await(t, time.Second, 1)
			st := statusOf(t, s, "f")
			assert.Equal(t, "webhook: file: outside the root in force (webhooks.file_root takes effect at restart)", st.LastError)
			assert.Equal(t, 2, st.Queued, "the events stay queued")
			assert.Equal(t, uint64(1), st.Failures)
			assert.Equal(t, "x.jsonl", st.Target)
			assert.NoFileExists(t, path)
		})
	}
	t.Run("lexical", func(t *testing.T) {
		for _, p := range []string{
			filepath.Join(root+"-evil", "a"), // a sibling sharing the prefix
			root,                             // the root itself
			"rel/x.jsonl",                    // not absolute
		} {
			f := deliverErr(t, newFileSink(root, p, 0, 1, nil), []byte("{}"))
			require.NotNil(t, f, p)
			assert.ErrorIs(t, f, errOutsideRoot, p)
		}
	})
}

func TestFileSymlinkEscape(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	symlink(t, outside, filepath.Join(root, "link"))
	victim := filepath.Join(outside, "x")
	symlink(t, victim, filepath.Join(root, "x.jsonl"))

	for _, rel := range []string{"link/x.jsonl", "link/sub/x.jsonl", "x.jsonl"} {
		f := deliverErr(t, newFileSink(root, filepath.Join(root, rel), 0, 1, nil), []byte("{}"))
		require.NotNil(t, f, rel)
		assert.NotContains(t, f.Error(), root, rel)
		assert.NotContains(t, f.Error(), outside, rel)
	}
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing is created outside")

	s, fa := newFileService(t, Options{})
	s.Apply(Config{FileRoot: root, Targets: []Target{{Name: "f", File: filepath.Join(root, "link", "x.jsonl")}}})
	handleN(t, s, 1, 1)
	fa.await(t, time.Second, 1)
	st := statusOf(t, s, "f")
	assert.Equal(t, "link/x.jsonl", st.Target)
	assert.True(t, strings.HasPrefix(st.LastError, "webhook: file: "), st.LastError)
	assert.Contains(t, st.LastError, " link")
	assert.NotContains(t, st.LastError, root)
	assert.Equal(t, uint64(1), st.Failures)
}

func TestFileRotateSymlink(t *testing.T) {
	for _, keep := range []int{1, 2} {
		t.Run(fmt.Sprintf("keep %d", keep), func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			victim := filepath.Join(outside, "victim")
			require.NoError(t, os.WriteFile(victim, []byte("VICTIM"), 0o600))
			path := filepath.Join(root, "events.jsonl")
			require.NoError(t, os.WriteFile(path, []byte("{\"old\":1}\n"), 0o600))
			symlink(t, victim, path+".1")

			k := newFileSink(root, path, 12, keep, nil)
			require.Nil(t, deliverErr(t, k, []byte(`{"new":1}`)))
			b, err := os.ReadFile(victim)
			require.NoError(t, err)
			assert.Equal(t, "VICTIM", string(b))
			fi, err := os.Lstat(path + ".1")
			require.NoError(t, err)
			assert.True(t, fi.Mode().IsRegular(), "the link inside the root is replaced")
			assert.Equal(t, []string{`{"old":1}`}, fileLines(t, path+".1"))
			assert.Equal(t, []string{`{"new":1}`}, fileLines(t, path))
		})
	}
}

func TestFileNotRegular(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "events.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Join(path, "in"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(path, "in", "f"), []byte("x"), 0o600))
	for _, maxBytes := range []int64{0, 1} {
		f := deliverErr(t, newFileSink(root, path, maxBytes, 2, nil), []byte("{}"))
		require.NotNil(t, f)
		assert.Equal(t, "webhook: file: lstat events.jsonl: not a regular file", f.Error())
	}
	assert.NoFileExists(t, path+".1")
	assert.NoDirExists(t, path+".1")
	assert.DirExists(t, path, "the directory keeps its name (N6)")
	assert.FileExists(t, filepath.Join(path, "in", "f"))

	t.Run("an in-root symlink to a directory", func(t *testing.T) {
		symlink(t, "events.jsonl", filepath.Join(root, "dir.jsonl"))
		f := deliverErr(t, newFileSink(root, filepath.Join(root, "dir.jsonl"), 1, 2, nil), []byte("{}"))
		require.NotNil(t, f)
		assert.NotContains(t, f.Error(), root)
		assert.NoFileExists(t, filepath.Join(root, "dir.jsonl.1"))
	})
}

func TestFileProtected(t *testing.T) {
	cfgBytes := []byte("server:\n  http: 127.0.0.1:0\n")
	needs := "is a file the server needs"
	unchanged := func(t *testing.T, p string) {
		t.Helper()
		b, err := os.ReadFile(p)
		require.NoError(t, err)
		assert.Equal(t, string(cfgBytes), string(b))
	}

	dir, root := t.TempDir(), t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, cfgBytes, 0o600))
	prot := []string{filepath.Join(dir, "missing.pem"), cfg} // one that cannot be stat'ed is skipped

	t.Run("a hard link", func(t *testing.T) {
		hl := filepath.Join(root, "hl.jsonl")
		if err := os.Link(cfg, hl); err != nil {
			t.Skipf("no hard links here: %v", err)
		}
		for _, maxBytes := range []int64{0, 1} { // with a rotation due, it is refused before anything moves
			f := deliverErr(t, newFileSink(root, hl, maxBytes, 2, prot), []byte("{}"))
			require.NotNil(t, f)
			assert.Contains(t, f.Error(), needs)
			unchanged(t, cfg)
			assert.FileExists(t, hl)
			assert.NoFileExists(t, hl+".1")
		}
	})
	t.Run("a rotation name", func(t *testing.T) {
		path := filepath.Join(root, "events.jsonl")
		require.NoError(t, os.WriteFile(path, []byte("{}\n"), 0o600))
		if err := os.Link(cfg, path+".2"); err != nil {
			t.Skipf("no hard links here: %v", err)
		}
		f := deliverErr(t, newFileSink(root, path, 1, 2, prot), []byte("{}"))
		require.NotNil(t, f)
		assert.Equal(t, "webhook: file: rotate events.jsonl.2: "+needs, f.Error())
		unchanged(t, cfg)
		unchanged(t, path+".2")
		assert.Equal(t, []string{"{}"}, fileLines(t, path))
	})
	t.Run("an in-root symlink", func(t *testing.T) {
		inner := filepath.Join(root, "conf", "config.yaml") // as when the root holds the config's directory
		require.NoError(t, os.MkdirAll(filepath.Dir(inner), 0o750))
		require.NoError(t, os.WriteFile(inner, cfgBytes, 0o600))
		symlink(t, filepath.Join("conf", "config.yaml"), filepath.Join(root, "sl.jsonl"))
		f := deliverErr(t, newFileSink(root, filepath.Join(root, "sl.jsonl"), 0, 1, []string{inner}), []byte("{}"))
		require.NotNil(t, f)
		assert.Equal(t, "webhook: file: open sl.jsonl: "+needs, f.Error())
		unchanged(t, inner)

		symlink(t, cfg, filepath.Join(root, "out.jsonl")) // pointing out: the root refuses it
		require.NotNil(t, deliverErr(t, newFileSink(root, filepath.Join(root, "out.jsonl"), 0, 1, prot), []byte("{}")))
		unchanged(t, cfg)
	})
	t.Run("a symlinked parent of the config's directory", func(t *testing.T) {
		base := t.TempDir()
		conf := filepath.Join(base, "conf")
		require.NoError(t, os.Mkdir(conf, 0o750))
		c := filepath.Join(conf, "config.yaml")
		require.NoError(t, os.WriteFile(c, cfgBytes, 0o600))
		alias := filepath.Join(base, "alias")
		symlink(t, conf, alias)
		for _, tc := range []struct{ root, prot string }{
			{alias, c}, // the root is reached through the symlink
			{conf, filepath.Join(alias, "config.yaml")}, // the protected path is
		} {
			f := deliverErr(t, newFileSink(tc.root, filepath.Join(tc.root, "config.yaml"), 1, 2, []string{tc.prot}), []byte("{}"))
			require.NotNil(t, f)
			assert.Contains(t, f.Error(), needs)
			unchanged(t, c)
			assert.NoFileExists(t, c+".1")
		}
	})
	t.Run("the config's temp name", func(t *testing.T) {
		p := filepath.Join(root, ".config.yaml.0123abcd.tmp")
		f := deliverErr(t, newFileSink(root, p, 0, 1, prot), []byte("{}"))
		require.NotNil(t, f)
		assert.Equal(t, "webhook: file: name .config.yaml.0123abcd.tmp: "+needs, f.Error())
		assert.NoFileExists(t, p)
		ok := filepath.Join(root, ".config.yaml.0123abcd.tmp.x")
		require.Nil(t, deliverErr(t, newFileSink(root, ok, 0, 1, prot), []byte("{}")), "only the exact form")
	})
}

func TestFileRootMissing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "hooks")
	path := filepath.Join(root, "events.jsonl")
	s, fa := newFileService(t, Options{})
	s.Apply(Config{FileRoot: root, Targets: []Target{{Name: "f", File: path}}})
	bodies := handleN(t, s, 1, 2)
	tm := fa.await(t, time.Second, 1)
	st := statusOf(t, s, "f")
	assert.Equal(t, "webhook: file: the file_root cannot be opened: "+syscall.ENOENT.Error(), st.LastError)
	assert.Equal(t, 2, st.Queued)
	assert.Equal(t, uint64(1), st.Failures)

	require.NoError(t, os.Mkdir(root, 0o750))
	fa.fire(tm)
	waitMetric(t, s, 2, "openstreamer_webhook_delivered_total", "target", "f")
	assert.Equal(t, strs(bodies), fileLines(t, path))
}

// TestFileNoHostPath pins F4: no byte of the root path, nor of a path
// outside it, is in the status or the log, whatever the failure.
func TestFileNoHostPath(t *testing.T) {
	var logs syncBuffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	root, outside, dir := t.TempDir(), t.TempDir(), t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("x: 1\n"), 0o600))
	symlink(t, outside, filepath.Join(root, "link"))
	require.NoError(t, os.Mkdir(filepath.Join(root, "dir.jsonl"), 0o750))
	hl := filepath.Join(root, "hl.jsonl")
	if err := os.Link(cfg, hl); err != nil {
		t.Skipf("no hard links here: %v", err)
	}

	s, _ := newFileService(t, Options{Logger: log, Protected: []string{cfg}})
	targets := []Target{
		{Name: "esc", File: filepath.Join(root, "link", "x.jsonl")},
		{Name: "dir", File: filepath.Join(root, "dir.jsonl")},
		{Name: "prot", File: hl},
		{Name: "out", File: filepath.Join(outside, "o.jsonl")},
		{Name: "ok", File: filepath.Join(root, "ok.jsonl")},
	}
	s.Apply(Config{FileRoot: root, Targets: targets})
	missing := filepath.Join(dir, "missing")
	s2, _ := newFileService(t, Options{Logger: log})
	s2.Apply(Config{FileRoot: missing, Targets: []Target{{Name: "miss", File: filepath.Join(missing, "m.jsonl")}}})
	handleN(t, s, 1, 1)
	handleN(t, s2, 1, 1)
	for _, tg := range targets[:4] {
		waitMetric(t, s, 1, "openstreamer_webhook_failures_total", "target", tg.Name, "reason", "file")
	}
	waitMetric(t, s, 1, "openstreamer_webhook_delivered_total", "target", "ok")
	waitMetric(t, s2, 1, "openstreamer_webhook_failures_total", "target", "miss", "reason", "file")
	require.Eventually(t, func() bool { return strings.Count(logs.String(), "webhook: target failing") == 5 },
		waitFor, time.Millisecond, "the failing lines")

	all := append(s.Status(), s2.Status()...)
	statusJSON, err := json.Marshal(all)
	require.NoError(t, err)
	for _, st := range all {
		if st.Name != "ok" {
			assert.NotEmpty(t, st.LastError, st.Name)
		}
	}
	for _, p := range []string{root, outside, dir} {
		assert.NotContains(t, string(statusJSON), p)
		assert.NotContains(t, logs.String(), p)
	}
	assert.Contains(t, logs.String(), "origin=link/x.jsonl")
}

func TestFileCutLine(t *testing.T) {
	t.Run("a cut line left by an earlier process", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "events.jsonl")
		require.NoError(t, os.WriteFile(path, []byte("{\"a\":1}\n{\"cut\":"), 0o600))
		require.Nil(t, deliverErr(t, newFileSink(root, path, 0, 1, nil), []byte(`{"b":2}`)))
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "{\"a\":1}\n{\"cut\":\n{\"b\":2}\n", string(b))
	})
	t.Run("a short write, then the retry", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "events.jsonl")
		s, fa := newFileService(t, Options{})
		var cut atomic.Bool
		s.sinkSeam = func(tg Target) sink {
			k := newFileSink(root, tg.File, tg.MaxBytes, tg.Keep, nil)
			k.write = func(f *os.File, b []byte) (int, error) {
				if cut.CompareAndSwap(false, true) {
					n, _ := f.Write(b[:len(b)/2])
					return n, errors.New("no space left on device")
				}
				return f.Write(b)
			}
			return k
		}
		s.Apply(Config{FileRoot: root, Targets: []Target{{Name: "f", File: path}}})
		bodies := handleN(t, s, 1, 4)
		tm := fa.await(t, time.Second, 1)
		assert.Equal(t, "webhook: file: write events.jsonl: no space left on device", statusOf(t, s, "f").LastError)
		fa.fire(tm)
		waitMetric(t, s, 4, "openstreamer_webhook_delivered_total", "target", "f")

		b, err := os.ReadFile(path)
		require.NoError(t, err)
		require.True(t, bytes.HasSuffix(b, []byte("\n")))
		bad := 0
		got := map[string]bool{}
		for _, line := range fileLines(t, path) {
			if !json.Valid([]byte(line)) {
				bad++
				continue
			}
			got[line] = true
		}
		assert.LessOrEqual(t, bad, 1, "only the cut line does not parse")
		for _, body := range bodies {
			assert.True(t, got[string(body)], "every event at least once: %s", body)
		}
	})
}

func TestFileInternals(t *testing.T) {
	r := t.TempDir()
	k := newFileSink(r, filepath.Join(r, "x"), 0, 1, nil)
	assert.Equal(t, 1000, k.batchMax())
	assert.Zero(t, k.batchWait())
	k.close()

	base := errors.New("boom")
	for _, err := range []error{
		&fs.PathError{Op: "open", Path: "/host/path", Err: base},
		&os.LinkError{Op: "rename", Old: "/host/a", New: "/host/b", Err: base},
		os.NewSyscallError("write", base),
		fmt.Errorf("w: %w", &fs.PathError{Op: "open", Path: "/host", Err: &os.SyscallError{Syscall: "x", Err: base}}),
	} {
		assert.Equal(t, base, innerFS(err))
	}
	assert.Equal(t, base, innerFS(base))
	assert.Equal(t, "webhook: file: open a/b: boom", fileErr("open", "a/b", &fs.PathError{Op: "open", Path: "/host/a/b", Err: base}).Error())

	t.Run("a cancelled batch is not written", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "events.jsonl")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := newFileSink(root, path, 0, 1, nil).deliver(ctx, [][]byte{[]byte("{}")})
		require.ErrorIs(t, err, context.Canceled)
		b, rerr := os.ReadFile(path)
		require.NoError(t, rerr)
		assert.Empty(t, b, "nothing written")
	})
	t.Run("the root is a file", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(root, nil, 0o600))
		f := deliverErr(t, newFileSink(root, filepath.Join(root, "x"), 0, 1, nil), []byte("{}"))
		require.NotNil(t, f)
		assert.True(t, strings.HasPrefix(f.Error(), "webhook: file: the file_root cannot be opened: "), f.Error())
		assert.NotContains(t, f.Error(), root)
	})
	t.Run("a parent that is a file", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "p"), nil, 0o600))
		f := deliverErr(t, newFileSink(root, filepath.Join(root, "p", "x"), 0, 1, nil), []byte("{}"))
		require.NotNil(t, f)
		assert.True(t, strings.HasPrefix(f.Error(), "webhook: file: mkdir p: "), f.Error())
	})
}
