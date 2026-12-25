package config

import "github.com/ntt0601zcoder/open-streamer/v2/internal/vod"

// checkVOD checks the vod section (R-V2) and returns its mounts. The errors
// are vod.New's, each naming its entry and never a path; with one, the
// mounts are the zero Mounts. An absent or empty section gives the zero
// Mounts and no error. It never looks at the file system.
func checkVOD(list []vod.Mount) (vod.Mounts, []error) {
	if len(list) == 0 {
		return vod.Mounts{}, nil
	}
	return vod.New(list)
}
