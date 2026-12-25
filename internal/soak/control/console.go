package control

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// consoleEvery is how often TailConsole looks at the file.
const consoleEvery = time.Second

// consoleErrs are the words that the console's tab writes as err.
var consoleErrs = []string{"", "timeout", "signed-out", "no-dashboard", "page-error", "other", "stopped"}

// TailConsole records each line that the console's long-lived tab adds to
// the file path, until ctx ends, whose error it returns. The lines that the
// file holds when TailConsole starts are left out, since the process before
// this one recorded them. A file that is not there is waited for, and one
// that takes the place of another is read from its first line.
func TailConsole(ctx context.Context, path string, rec func(soak.Record)) error {
	t := consoleTail{path: path}
	t.next()
	return t.run(ctx, consoleEvery, rec)
}

// consoleTail is a place in a file that grows.
type consoleTail struct {
	path   string
	begun  bool        // next was called before
	file   os.FileInfo // the file read last; nil: there was none
	offset int64       // after the last whole line read of it
}

func (t *consoleTail) run(ctx context.Context, every time.Duration, rec func(soak.Record)) error {
	for {
		for _, line := range t.next() {
			if tab, ok := consoleLine(line); ok {
				rec(soak.Record{Kind: "console", Console: &tab})
			}
		}
		if err := RealClock().Sleep(ctx, every); err != nil {
			return err
		}
	}
}

// next returns the whole lines that were added since the last call, and
// none at the first.
func (t *consoleTail) next() [][]byte {
	first := !t.begun
	t.begun = true
	f, err := os.Open(t.path)
	if err != nil {
		t.file, t.offset = nil, 0
		return nil
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	if !os.SameFile(t.file, info) || info.Size() < t.offset {
		t.offset = 0
	}
	t.file = info
	b, err := io.ReadAll(io.NewSectionReader(f, t.offset, info.Size()-t.offset))
	if err != nil {
		return nil // it is read again at the next call
	}
	whole := bytes.LastIndexByte(b, '\n') + 1 // the rest is a line in progress
	t.offset += int64(whole)
	if first || whole == 0 {
		return nil
	}
	return bytes.Split(b[:whole-1], []byte("\n"))
}

// consoleLine reads one line of the tab. It is false for a line that is no
// sample, such as one that a reboot cut: the tab's silence tells of it.
func consoleLine(line []byte) (soak.ConsoleTab, bool) {
	var s struct {
		At         time.Time `json:"at"`
		OK         bool      `json:"ok"`
		Err        string    `json:"err"`
		Heap       float64   `json:"heap"`
		Nodes      float64   `json:"nodes"`
		Cards      float64   `json:"cards"`
		Reconnects float64   `json:"reconnects"`
	}
	if json.Unmarshal(line, &s) != nil || s.At.IsZero() {
		return soak.ConsoleTab{}, false
	}
	if !slices.Contains(consoleErrs, s.Err) {
		s.Err = "other"
	}
	return soak.ConsoleTab{
		At: s.At, OK: s.OK, Err: s.Err, Heap: uint64(max(s.Heap, 0)), Nodes: uint64(max(s.Nodes, 0)),
		Cards: int(s.Cards), Reconnects: int(s.Reconnects),
	}, true
}
