package load

import (
	"path/filepath"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// MediaMTX is the relay, detached, with the mediamtx.yml of the data
// directory dir as its config.
func MediaMTX(p soak.Plan, dir string) Spec {
	return Spec{
		Name: mediaMTXName, Image: p.Images.MediaMTX, Detach: true,
		Mounts: []Mount{{Host: filepath.Join(dir, "mediamtx.yml"), Container: "/mediamtx.yml", ReadOnly: true}},
	}
}
