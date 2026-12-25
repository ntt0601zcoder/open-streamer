package sample

import (
	"path/filepath"
	"runtime"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// ReadTool reads this process, below root, which is /proc. What cannot be
// read stays zero.
func ReadTool(root string) soak.ToolStats {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	out := soak.ToolStats{Heap: m.HeapInuse, Goroutines: runtime.NumGoroutine()}
	if p, err := readProc(filepath.Join(root, "self")); err == nil {
		out.RSS, out.CPU = p.RSS, p.CPU
	}
	return out
}
