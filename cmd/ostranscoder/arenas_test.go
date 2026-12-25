//go:build libav

package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asticode/go-astiav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/wire"
)

// envArenas makes the test binary, run as the child (envChild), print
// arenaBound and arenasUnderThreads and exit, for TestArenaBound.
const envArenas = "OSTX_TEST_ARENAS"

// The variables by which the environment sets glibc's arenas itself.
const (
	envArenaMax = "MALLOC_ARENA_MAX"
	envTunables = "GLIBC_TUNABLES"
)

// childEnv is the environment of a child that is the test binary running
// main, without the variables that set glibc's arenas, then with extra.
func childEnv(extra ...string) []string {
	env := []string{envChild + "=1"}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, envArenaMax+"=") && !strings.HasPrefix(kv, envTunables+"=") {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}

// arenaThreads is the number of threads that hold a buffer of malloc's while
// the child of TestArenaBound counts the arenas. glibc gives each of them an
// arena of its own while it may make one, so an unbounded malloc ends with
// one more than that.
const arenaThreads = 8

// arenasUnderThreads returns the number of arenas malloc has made once
// arenaThreads threads each hold a buffer of its own.
func arenasUnderThreads() int {
	held, done := make(chan struct{}), make(chan struct{})
	for range arenaThreads {
		go func() {
			runtime.LockOSThread() // one thread for each goroutine, until it ends
			f := astiav.AllocFrame()
			defer f.Free()
			held <- struct{}{}
			<-done
		}()
	}
	for range arenaThreads {
		<-held
	}
	defer close(done)
	return arenaCount()
}

// TestArenaBound: the child bounds glibc's malloc to arenaMax arenas when
// it is loaded, and leaves them to an environment that sets them to a
// number above zero. The child tells the bound it set and the arenas that
// malloc made under arenaThreads threads: glibc itself keeps to the bound.
func TestArenaBound(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the bound is glibc's")
	}
	const tunable = envTunables + "=glibc.malloc.arena_max="
	for _, tc := range []struct {
		name   string
		env    []string
		bound  int
		arenas int
	}{
		{"default", nil, arenaMax, arenaMax},
		{"another tunable", []string{envTunables + "=glibc.malloc.tcache_count=7"}, arenaMax, arenaMax},
		{"empty variable", []string{envArenaMax + "="}, arenaMax, arenaMax},
		{"zero", []string{envArenaMax + "=0"}, arenaMax, arenaMax},
		{"no number", []string{envArenaMax + "=many"}, arenaMax, arenaMax},
		{"number then text", []string{envArenaMax + "=4x"}, arenaMax, arenaMax},
		{"number too large", []string{envArenaMax + "=99999999999999999999999"}, arenaMax, arenaMax},
		{"tunable of zero", []string{tunable + "0"}, arenaMax, arenaMax},
		{"tunable set to 4, then to zero", []string{tunable + "4:glibc.malloc.arena_max=0"}, arenaMax, arenaMax},
		{"tunables with an empty item", []string{tunable + "4:"}, arenaMax, arenaMax},
		{"tunables with an item without a value", []string{tunable + "4:bogus"}, arenaMax, arenaMax},
		{"tunables with an item of two values", []string{tunable + "4:glibc.malloc.tcache_count=7=7"}, arenaMax, arenaMax},
		{"tunable with two values", []string{tunable + "4=4"}, arenaMax, arenaMax},
		{"tunable of another name", []string{envTunables + "=glibc.malloc.arena_test=4:x.glibc.malloc.arena_max=4"}, arenaMax, arenaMax},
		{"MALLOC_ARENA_MAX", []string{envArenaMax + "=4"}, 0, 4},
		{"GLIBC_TUNABLES, last of two", []string{envTunables + "=glibc.malloc.tcache_count=7:glibc.malloc.arena_max=4"}, 0, 4},
		{"tunable set to zero, then to 4", []string{tunable + "0:glibc.malloc.arena_max=4"}, 0, 4},
		{"GLIBC_TUNABLES, first of two", []string{tunable + "4:glibc.malloc.tcache_count=7"}, 0, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$") //nolint:gosec // the test binary itself
			cmd.Env = childEnv(append(tc.env, envArenas+"=1")...)
			out, err := cmd.Output()
			require.NoError(t, err)
			assert.Equal(t, fmt.Sprintf("bound %d arenas %d", tc.bound, tc.arenas), strings.TrimSpace(string(out)))
		})
	}
}

// residentKB is the memory the process pid holds, in kB: VmRSS plus VmSwap
// of its /proc status.
func residentKB(t *testing.T, pid int) int {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	require.NoError(t, err)
	total, seen := 0, 0
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) >= 2 && (f[0] == "VmRSS:" || f[0] == "VmSwap:") {
			kb, err := strconv.Atoi(f[1])
			require.NoError(t, err)
			total += kb
			seen++
		}
	}
	require.Equal(t, 2, seen, "VmRSS and VmSwap in the status")
	return total
}

// waitIn waits until the child reports, in a Stats, that it has handled n
// Frame messages: Stats are written between two messages, so everything the
// frames allocate and free is done.
func (h *host) waitIn(t *testing.T, n uint64) {
	t.Helper()
	require.Eventually(t, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		for i := len(h.msgs) - 1; i >= 0; i-- {
			if st, ok := h.msgs[i].(wire.Stats); ok {
				return st.In >= n
			}
		}
		return false
	}, childTimeout, 50*time.Millisecond, "the child did not handle %d frames", n)
}

// The loops of TestChildMemory. The first plateauWarmup loops are the
// allocator's own warm-up: each of the first builds frees larger mapped
// buffers than the last, which raises glibc's mmap threshold and moves the
// next build's buffers into the heap, where they stay until the build ends.
// After them the child may hold at most plateauGrowth times as much, up to
// plateauLoops, and once drained at most drainedShare of that.
const (
	plateauWarmup = 12
	plateauLoops  = 40
	plateauGrowth = 1.25
	drainedShare  = 0.6
)

// TestChildMemory: a source that loops, each loop one GOP in a new epoch,
// leaves the child's memory where a warm-up put it, and a child whose build
// was drained has given the memory of its pictures back. A drain is what
// gives it back, not silence: a child that only waits for its next frame
// keeps its build, and what the build holds.
//
// Each new epoch closes the decoder and every encoder and opens them again,
// with new threads. Before the bound on glibc's arenas (arenas.c) and the
// trim after a drain (native's trimHeap), each generation of threads took
// its buffers from other arenas than the last one freed them into, and free
// kept them all. The child of this ladder then held 0.5 GB after 12 loops
// and 1 GB after 40, and as much once drained; with the bound alone, 0.3 GB
// and 0.37 GB, and 0.31 GB drained. It now holds 0.2 GB throughout, and
// 0.05 GB drained (0.24 GB and 0.08 GB under the race detector).
func TestChildMemory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	gop := firstGOP(t)
	span := gop[len(gop)-1].DTS - gop[0].DTS + (gop[1].DTS - gop[0].DTS)

	a, b := socketpair(t)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$") //nolint:gosec // the test binary itself
	cmd.Env = childEnv()
	cmd.ExtraFiles = []*os.File{a}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Start())
	a.Close()
	h := newHost(t, fileConn(t, b))
	require.NoError(t, h.send(wire.Configure{Rungs: []wire.Rung{
		{Height: 720, BitrateKbps: 2500}, {Height: 480, BitrateKbps: 1200},
	}}))

	// held sends the loops from to to, waits until the child has handled
	// every frame sent, and returns what it holds then, with the last
	// loop's build open.
	sent := uint64(0)
	held := func(from, to int) int {
		for l := from; l < to; l++ {
			frames := make([]media.Frame, len(gop))
			for i, f := range gop {
				f.PTS += int64(l) * span
				f.DTS += int64(l) * span
				f.Epoch = uint32(l)
				frames[i] = f
			}
			require.NoError(t, h.sendFrames(frames))
			sent += uint64(len(frames))
		}
		h.waitIn(t, sent)
		return residentKB(t, cmd.Process.Pid)
	}
	warm := held(0, plateauWarmup)
	end := held(plateauWarmup, plateauLoops)

	// A Discontinuity drains the build. The frame after it is no key, so
	// the child counts it and drops it: once it is counted, the drain is
	// done.
	late := gop[1]
	late.PTS += plateauLoops * span
	late.DTS += plateauLoops * span
	late.Epoch = plateauLoops - 1
	require.NoError(t, h.send(wire.Discontinuity{}, wire.Frame{Rung: -1, F: late}))
	sent++
	h.waitIn(t, sent)
	drained := residentKB(t, cmd.Process.Pid)

	require.NoError(t, h.send(wire.Stop{}))
	require.NoError(t, cmd.Wait(), "stderr: %s", stderr.String())
	<-h.done

	t.Logf("held %d kB after %d loops, %d kB after %d, %d kB drained", warm, plateauWarmup, end, plateauLoops, drained)
	assert.LessOrEqual(t, float64(end), plateauGrowth*float64(warm), "the child grew after its warm-up")
	assert.LessOrEqual(t, float64(drained), drainedShare*float64(end), "the drained child kept its pictures")
}
