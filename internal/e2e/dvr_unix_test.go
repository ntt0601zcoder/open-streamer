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

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// The DVR scenario that needs Unix process groups: TestDVRKill runs the
// server as a process of its own and kills it with SIGKILL while it records.

// dvrProc is a server process of cmd/openstreamer in a process group of
// its own.
type dvrProc struct {
	cmd   *exec.Cmd
	log   srvLog // its stderr
	done  chan struct{}
	err   error
	addrs server.Addrs
}

// dvrBuild builds cmd/openstreamer into a new directory and returns the
// binary.
func dvrBuild(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "openstreamer")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, "../../cmd/openstreamer").CombinedOutput()
	require.NoError(t, err, "go build: %s", e2eShow(out))
	return bin
}

// dvrSpawn starts bin on the config file path and waits until it prints
// its HTTP and API listeners. The test's cleanup kills its group.
func dvrSpawn(t *testing.T, bin, path string) *dvrProc {
	t.Helper()
	p := &dvrProc{done: make(chan struct{})}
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
	deadline := time.After(dvrWait)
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
func (p *dvrProc) kill() {
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	<-p.done
}

// dvrHarness is the process as a scenario's server: its API as the editor.
func (p *dvrProc) dvrHarness(path, dir string) *dvrHarness {
	return &dvrHarness{harness: &harness{addrs: p.addrs, path: path, user: editorUser, password: editorPW, logs: &p.log}, dir: dir, asEditor: true}
}

// TestDVRKill (R-DV1.3, R-DV8): a server process killed with SIGKILL while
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
func TestDVRKill(t *testing.T) {
	t.Parallel()
	bin := dvrBuild(t)
	root := t.TempDir()
	dir, path := filepath.Join(root, "dvr"), filepath.Join(root, "openstreamer.yaml")
	// cmd/openstreamer requires auth.Iterations: the editor's hash at it,
	// and no viewer.
	text := serverConfig("streams:\n"+
		"  - name: "+dvrName+"\n"+
		"    inputs:\n      - url: \""+fixtureSource(t)+"\"\n"+
		"    outputs: {hls: true, dash: true}\n"+
		"    dvr: {retention_hours: 24}\n", "")
	text = replaceOnce(t, text, passwordHash(editorPW), auth.NewHash(editorPW, []byte("0123456789abcdef"), auth.Iterations).String())
	text = replaceOnce(t, text, "  - name: "+viewerUser+"\n    role: viewer\n    password: \""+passwordHash(viewerPW)+"\"\n", "")
	text += "\n# The recordings.\ndvr:\n  dir: " + strconv.Quote(dir) + "\n"
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))

	p1 := dvrSpawn(t, bin, path)
	m := p1.dvrHarness(path, dir)
	first := m.waitDoc(t, dvrName, "5 segments", func(in api.DVRInfo) bool { return in.Recording && in.Segments >= 5 })
	require.Len(t, first.Ranges, 1, "%s", dvrShow(first))
	p1.kill()

	// The stream disabled on disk, then a second process on the same files.
	text = replaceOnce(t, text, "  - name: "+dvrName+"\n", "  - name: "+dvrName+"\n    disabled: true\n")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	p2 := dvrSpawn(t, bin, path)
	m = p2.dvrHarness(path, dir)
	in := m.waitDoc(t, dvrName, "the recording", func(in api.DVRInfo) bool { return in.Oldest != nil })
	assert.GreaterOrEqual(t, in.Segments, first.Segments, "nothing written is lost")
	require.Len(t, in.Ranges, 1, "%s", dvrShow(in))
	assert.Empty(t, in.Gaps)
	assert.Equal(t, first.Ranges[0].From.Time(), in.Ranges[0].From.Time(), "the range begins where it began")
	assert.False(t, in.Ranges[0].To.Time().Before(first.Ranges[0].To.Time()), "the range ends at or after where it ended")
	assert.False(t, in.Recording)
	assert.False(t, in.Attached)
	_, es := m.v0(t, dvrName, "window=7200")
	assert.Len(t, es, int(in.Segments), "every segment is listed") //nolint:gosec // a few segments
	m.checkTimeline(t, in)
	rec := filepath.Join(dir, dvrName)
	assert.Empty(t, dvrFiles(t, rec, ".tmp"), "no temp file after the open")

	// Enabled on a UDP input nobody sends to: attached, nothing packaged.
	sp := spec.Stream{
		Name:    dvrName,
		Inputs:  []spec.Input{{URL: "udp://127.0.0.1:" + strconv.Itoa(freeUDPPort(t))}},
		Outputs: &spec.Outputs{HLS: true, DASH: true},
		DVR:     &spec.DVR{RetentionHours: 24},
	}
	code, applied := m.harness.put(t, sp)
	require.Equal(t, 200, code, "enable: %s", applied)
	// Recording reads true until the newest recorded time is older than
	// the open-gap threshold (R-DV23), then false while nothing arrives.
	att := m.waitDoc(t, dvrName, "attached", func(in api.DVRInfo) bool { return in.Attached })
	idle := m.waitDoc(t, dvrName, "attached, not recording", func(in api.DVRInfo) bool { return in.Attached && !in.Recording })
	for _, d := range []api.DVRInfo{att, idle} {
		assert.Len(t, d.Ranges, 1, "%s", dvrShow(d))
		assert.Equal(t, in.Segments, d.Segments, "nothing packaged")
		assert.Equal(t, api.DVRDropped{}, d.Dropped, "nothing dropped")
	}

	// Back to the fixture, a live edit: the same session records.
	sp.Inputs = []spec.Input{{URL: fixtureSource(t)}}
	m.put(t, sp, "live")
	in = m.waitDoc(t, dvrName, "two ranges", func(in api.DVRInfo) bool { return in.Recording && len(in.Ranges) == 2 })
	in = m.newestPast(t, dvrName, in.Ranges[1].From.Time().Add(5*time.Second))
	require.Len(t, in.Ranges, 2, "%s", dvrShow(in))
	m.checkTimeline(t, in)
	q := dvrCover(in.Ranges[0].From.Time(), in.Ranges[0].To.Time())
	dvrConform(t, m.dvrURL(dvrName, "index.m3u8", q), true, false, false)
	dvrConform(t, m.dvrURL(dvrName, "index.mpd", q), true, false, false)
	_, _, es = m.across(t, in, time.Time{}, false)
	dvrHole(t, es, in.Gaps[0])
	j := dvrJumps(es)[0]
	tb, nb := dvrPart(t, es[j-1].uri)
	ta, na := dvrPart(t, es[j].uri)
	assert.Equal(t, tb, ta, "the video track")
	assert.Equal(t, nb+1+64, na, "the first part after the kill is 64 above the next one before it")

	assert.Empty(t, dvrFiles(t, rec, ".tmp"), "no temp file")
	idx := dvrFiles(t, rec, ".idx")
	ids := make([]string, 0, len(idx))
	for _, f := range idx {
		ids = append(ids, strings.TrimSuffix(f, ".idx"))
	}
	require.GreaterOrEqual(t, len(ids), 2, "a chunk before the kill and the open one")
	sums := dvrFiles(t, rec, ".sum")
	for _, id := range ids[:len(ids)-1] {
		assert.True(t, slices.Contains(sums, id+".sum"), "chunk %s is sealed", id)
	}
	assert.False(t, slices.Contains(sums, ids[len(ids)-1]+".sum"), "the open chunk has no summary")

	// A clean stop.
	require.NoError(t, syscall.Kill(-p2.cmd.Process.Pid, syscall.SIGINT))
	select {
	case <-p2.done:
		assert.NoError(t, p2.err, "the clean stop's exit")
	case <-time.After(dvrWait):
		assert.Fail(t, "the second process did not stop on SIGINT")
	}
}
