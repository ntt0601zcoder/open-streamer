package load

import (
	"path/filepath"
	"strconv"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// VODFile makes the two files of the VOD mount in outDir, in one run and as
// fast as it goes: loop.mp4 of the plan's VODSeconds, and short.mp4 of
// ShortVODSeconds. It replaces files that are there.
func VODFile(p soak.Plan, outDir string) Spec {
	file := func(name string, seconds int) []string {
		return append(coded(360, 50), "-t", strconv.Itoa(seconds), "-movflags", "+faststart", "-f", "mp4", filepath.Join(outDir, name))
	}
	s := ffmpeg(p, vodName, quiet, []string{"-y"}, marked(360), file("loop.mp4", p.VODSeconds), file("short.mp4", soak.ShortVODSeconds))
	s.Mounts = []Mount{{Host: outDir, Container: outDir}}
	return s
}
