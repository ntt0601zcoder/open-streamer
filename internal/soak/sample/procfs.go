package sample

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// clockTicks is the unit of the CPU times in /proc, a second's hundredth,
// which ossoak's preflight checks.
const clockTicks = 100

const (
	childComm = "ostranscoder"
	// noStream names a child that the status names for no stream: one of
	// thumbnails alone, whose PID it does not give, and every one while it
	// cannot be read.
	noStream = "thumbnailer"
)

// ReadProc reads a process below root, which is /proc. Its FDs are -1 when
// they cannot be read, as those of another user's process. The error names
// no path.
func ReadProc(root string, pid int) (soak.Proc, error) {
	if pid <= 0 { // no process
		return soak.Proc{}, fmt.Errorf("sample: read a process: %w", failUnreadable)
	}
	p, err := readProc(filepath.Join(root, strconv.Itoa(pid)))
	if err != nil {
		return soak.Proc{}, fmt.Errorf("sample: read a process: %w", failed(err))
	}
	p.PID = pid
	return p, nil
}

func readProc(dir string) (soak.Proc, error) {
	st, err := readStat(dir)
	if err != nil {
		return soak.Proc{}, err
	}
	b, err := readFile(filepath.Join(dir, "status"))
	if err != nil {
		return soak.Proc{}, err
	}
	p := soak.Proc{CPU: st.cpu, Start: st.start, FDs: -1}
	hasRSS := false
	for line := range strings.Lines(string(b)) {
		key, value, _ := strings.Cut(line, ":")
		var err error
		switch key {
		case "VmRSS":
			hasRSS = true
			p.RSS, err = kib(value)
		case "VmSwap":
			p.Swap, err = kib(value)
		case "Threads":
			p.Threads, err = strconv.Atoi(strings.TrimSpace(value))
		case "FDSize":
			p.FDSize, err = strconv.Atoi(strings.TrimSpace(value))
		}
		if err != nil {
			return soak.Proc{}, failParse
		}
	}
	if !hasRSS { // it has ended, and its parent has not waited for it yet
		return soak.Proc{}, failUnreadable
	}
	if fds, err := listDir(filepath.Join(dir, "fd")); err == nil {
		p.FDs = len(fds)
	}
	return p, nil
}

// kib is a size as /proc writes it, in bytes.
func kib(text string) (uint64, error) {
	n, err := strconv.ParseUint(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "kB")), 10, 64)
	return n << 10, err
}

// procStat is what the soak reads of /proc/<pid>/stat.
type procStat struct {
	comm       string
	ppid       int
	cpu, start float64 // seconds
}

func readStat(dir string) (procStat, error) {
	b, err := readFile(filepath.Join(dir, "stat"))
	if err != nil {
		return procStat{}, err
	}
	text := string(b)
	// The name stands in parentheses and may hold any, so it ends at the last.
	open, end := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
	if open < 0 || end < open {
		return procStat{}, failParse
	}
	f := strings.Fields(text[end+1:]) // from field 3 on
	if len(f) < 20 {
		return procStat{}, failParse
	}
	ppid, e1 := strconv.Atoi(f[1])
	utime, e2 := strconv.ParseUint(f[11], 10, 64)
	stime, e3 := strconv.ParseUint(f[12], 10, 64)
	start, e4 := strconv.ParseUint(f[19], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
		return procStat{}, failParse
	}
	return procStat{
		comm: text[open+1 : end], ppid: ppid,
		cpu: float64(utime+stime) / clockTicks, start: float64(start) / clockTicks,
	}, nil
}

// processes reads the server, how often systemd restarted it, and its
// children. They are found by their parent, so they are read while the API
// is down too.
func (s *Sampler) processes(ctx context.Context) (server soak.Proc, restarts int, children []soak.Proc, err error) {
	pid, restarts, err := s.serverPID(ctx)
	if err != nil {
		return soak.Proc{}, restarts, nil, err
	}
	server, err = ReadProc(s.o.Proc, pid)
	if err != nil {
		return soak.Proc{}, restarts, nil, err
	}
	children, err = readChildren(s.o.Proc, pid)
	return server, restarts, children, err
}

// readChildren reads the transcoders whose parent is pid, by their PIDs. One
// that ends meanwhile is left out.
func readChildren(root string, pid int) ([]soak.Proc, error) {
	names, err := listDir(root)
	if err != nil {
		return nil, err
	}
	var out []soak.Proc
	for _, name := range names {
		n, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		st, err := readStat(filepath.Join(root, name))
		if err != nil || st.ppid != pid || st.comm != childComm {
			continue
		}
		if p, err := ReadProc(root, n); err == nil {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b soak.Proc) int { return cmp.Compare(a.PID, b.PID) })
	return out, nil
}

// nameChildren names each child by the stream whose status has its PID.
func nameChildren(children []soak.Proc, streams []soak.StreamState) {
	for i := range children {
		children[i].Name = noStream
		for _, st := range streams {
			if st.TranscoderPID == children[i].PID {
				children[i].Name = st.Name
			}
		}
	}
}
