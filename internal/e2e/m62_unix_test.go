//go:build unix

package e2e

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/api"
	"github.com/ntt0601zcoder/open-streamer/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/internal/server"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
)

// m62Proc is a server process of cmd/openstreamer in a process group of
// its own.
type m62Proc struct {
	cmd   *exec.Cmd
	log   m5aLog // its stderr
	done  chan struct{}
	err   error
	addrs server.Addrs
}

// m62Build builds cmd/openstreamer into a new directory and returns the
// binary.
func m62Build(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "openstreamer")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, "../../cmd/openstreamer").CombinedOutput()
	require.NoError(t, err, "go build: %s", e2eShow(out))
	return bin
}

// m62Spawn starts bin on the config file path and waits until it prints
// its HTTP and API listeners. The test's cleanup kills its group.
func m62Spawn(t *testing.T, bin, path string) *m62Proc {
	t.Helper()
	p := &m62Proc{done: make(chan struct{})}
	p.cmd = exec.CommandContext(context.Background(), bin, "-config", path) //nolint:gosec // the binary the test built
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.Stderr = &p.log
	stdout, err := p.cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, p.cmd.Start())
	lines := make(chan string, 16)
	var wg sync.WaitGroup
	wg.Go(func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			default:
			}
		}
	})
	go func() {
		wg.Wait()
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		p.kill()
		if t.Failed() {
			var keep []string
			for line := range strings.SplitSeq(p.log.String(), "\n") {
				if !strings.Contains(line, `"api: request"`) && !strings.Contains(line, `"media: request"`) {
					keep = append(keep, line)
				}
			}
			t.Logf("the server process's log, its requests left out:\n%s", e2eShow(strings.Join(keep, "\n")))
		}
	})
	deadline := time.After(m62Wait)
	for p.addrs.HTTP == "" || p.addrs.API == "" {
		select {
		case line := <-lines:
			name, addr, _ := strings.Cut(line, " ")
			switch name {
			case "http":
				p.addrs.HTTP = addr
			case "api":
				p.addrs.API = addr
			}
		case <-p.done:
			require.Failf(t, "the server process exited", "%v: %s", p.err, e2eShow(p.log.String()))
		case <-deadline:
			require.Failf(t, "the server process printed no listeners", "%s", e2eShow(p.log.String()))
		}
	}
	return p
}

// kill sends SIGKILL to the process's group and waits for it; it is
// idempotent.
func (p *m62Proc) kill() {
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	<-p.done
}

// m62 is the process as a scenario's server: its API as the editor.
func (p *m62Proc) m62(path, dir string) *m62 {
	return &m62{m5a: &m5a{addrs: p.addrs, path: path, user: m5aEditor, password: m5aEditorPW, logs: &p.log}, dir: dir, asEditor: true}
}

// TestM62Kill (R-DV1.3, R-DV8): a server process killed with SIGKILL while
// recording loses nothing it wrote: a second process on the same files
// lists every segment, the first range begins where it began and ends at
// or after where it ended; the second process, started with the stream
// disabled, shows that one range and nothing recording; enabled on a UDP
// input nobody sends to, the feed is attached and records nothing (no
// drop either); edited back to the fixture (a live edit) it records again:
// exactly two ranges and the gap; a range over the first is conform, a
// range across the kill is conform with one reset; no .tmp remains, every
// chunk but the open one is sealed, and part numbers after the kill are 64
// above the next one before it.
func TestM62Kill(t *testing.T) {
	t.Parallel()
	bin := m62Build(t)
	root := t.TempDir()
	dir, path := filepath.Join(root, "dvr"), filepath.Join(root, "openstreamer.yaml")
	// cmd/openstreamer requires auth.Iterations: the editor's hash at it,
	// and no viewer.
	text := m5aConfig("streams:\n"+
		"  - name: "+m62Name+"\n"+
		"    inputs:\n      - url: \""+m5aSource(t)+"\"\n"+
		"    outputs: {hls: true, dash: true}\n"+
		"    dvr: {retention_hours: 24}\n", "")
	text = m5aOnce(t, text, m5aHash(m5aEditorPW), auth.NewHash(m5aEditorPW, []byte("0123456789abcdef"), auth.Iterations).String())
	text = m5aOnce(t, text, "  - name: "+m5aViewer+"\n    role: viewer\n    password: \""+m5aHash(m5aViewerPW)+"\"\n", "")
	text += "\n# The recordings.\ndvr:\n  dir: " + strconv.Quote(dir) + "\n"
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))

	p1 := m62Spawn(t, bin, path)
	m := p1.m62(path, dir)
	first := m.waitDoc(t, m62Name, "5 segments", func(in api.DVRInfo) bool { return in.Recording && in.Segments >= 5 })
	require.Len(t, first.Ranges, 1, "%s", m62Show(first))
	p1.kill()

	// The stream disabled on disk, then a second process on the same files.
	text = m5aOnce(t, text, "  - name: "+m62Name+"\n", "  - name: "+m62Name+"\n    disabled: true\n")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	p2 := m62Spawn(t, bin, path)
	m = p2.m62(path, dir)
	in := m.waitDoc(t, m62Name, "the recording", func(in api.DVRInfo) bool { return in.Oldest != nil })
	assert.GreaterOrEqual(t, in.Segments, first.Segments, "nothing written is lost")
	require.Len(t, in.Ranges, 1, "%s", m62Show(in))
	assert.Empty(t, in.Gaps)
	assert.Equal(t, first.Ranges[0].From.Time(), in.Ranges[0].From.Time(), "the range begins where it began")
	assert.False(t, in.Ranges[0].To.Time().Before(first.Ranges[0].To.Time()), "the range ends at or after where it ended")
	assert.False(t, in.Recording)
	assert.False(t, in.Attached)
	_, es := m.v0(t, m62Name, "window=7200")
	assert.Len(t, es, int(in.Segments), "every segment is listed") //nolint:gosec // a few segments
	m.checkTimeline(t, in)
	rec := filepath.Join(dir, m62Name)
	assert.Empty(t, m62Files(t, rec, ".tmp"), "no temp file after the open")

	// Enabled on a UDP input nobody sends to: attached, nothing packaged.
	sp := spec.Stream{
		Name:    m62Name,
		Inputs:  []spec.Input{{URL: "udp://127.0.0.1:" + strconv.Itoa(freeUDPPort(t))}},
		Outputs: &spec.Outputs{HLS: true, DASH: true},
		DVR:     &spec.DVR{RetentionHours: 24},
	}
	code, applied := m.m5a.put(t, sp)
	require.Equal(t, 200, code, "enable: %s", applied)
	// Recording reads true until the newest recorded time is older than
	// the open-gap threshold (R-DV23), then false while nothing arrives.
	att := m.waitDoc(t, m62Name, "attached", func(in api.DVRInfo) bool { return in.Attached })
	idle := m.waitDoc(t, m62Name, "attached, not recording", func(in api.DVRInfo) bool { return in.Attached && !in.Recording })
	for _, d := range []api.DVRInfo{att, idle} {
		assert.Len(t, d.Ranges, 1, "%s", m62Show(d))
		assert.Equal(t, in.Segments, d.Segments, "nothing packaged")
		assert.Equal(t, api.DVRDropped{}, d.Dropped, "nothing dropped")
	}

	// Back to the fixture, a live edit: the same session records.
	sp.Inputs = []spec.Input{{URL: m5aSource(t)}}
	m.put(t, sp, "live")
	in = m.waitDoc(t, m62Name, "two ranges", func(in api.DVRInfo) bool { return in.Recording && len(in.Ranges) == 2 })
	in = m.newestPast(t, m62Name, in.Ranges[1].From.Time().Add(5*time.Second))
	require.Len(t, in.Ranges, 2, "%s", m62Show(in))
	m.checkTimeline(t, in)
	q := m62Cover(in.Ranges[0].From.Time(), in.Ranges[0].To.Time())
	m62Conform(t, m.dvrURL(m62Name, "index.m3u8", q), true, false, false)
	m62Conform(t, m.dvrURL(m62Name, "index.mpd", q), true, false, false)
	_, _, es = m.across(t, in, time.Time{}, false)
	m62Hole(t, es, in.Gaps[0])
	j := m62Jumps(es)[0]
	tb, nb := m62Part(t, es[j-1].uri)
	ta, na := m62Part(t, es[j].uri)
	assert.Equal(t, tb, ta, "the video track")
	assert.Equal(t, nb+1+64, na, "the first part after the kill is 64 above the next one before it")

	assert.Empty(t, m62Files(t, rec, ".tmp"), "no temp file")
	idx := m62Files(t, rec, ".idx")
	ids := make([]string, 0, len(idx))
	for _, f := range idx {
		ids = append(ids, strings.TrimSuffix(f, ".idx"))
	}
	require.GreaterOrEqual(t, len(ids), 2, "a chunk before the kill and the open one")
	sums := m62Files(t, rec, ".sum")
	for _, id := range ids[:len(ids)-1] {
		assert.True(t, slices.Contains(sums, id+".sum"), "chunk %s is sealed", id)
	}
	assert.False(t, slices.Contains(sums, ids[len(ids)-1]+".sum"), "the open chunk has no summary")

	// A clean stop.
	require.NoError(t, syscall.Kill(-p2.cmd.Process.Pid, syscall.SIGINT))
	select {
	case <-p2.done:
		assert.NoError(t, p2.err, "the clean stop's exit")
	case <-time.After(m62Wait):
		assert.Fail(t, "the second process did not stop on SIGINT")
	}
}
