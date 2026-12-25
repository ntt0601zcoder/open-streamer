package transcode

import "github.com/ntt0601zcoder/open-streamer/v2/internal/media"

// grid decides the rendition keyframes on the source's main video frames,
// in decode order (D3 of the v2.0.1 rendition amendment). With interval 0
// a frame is a key exactly when the source's is. With an interval, the
// grid starts disarmed, and reset disarms it again: no frame is then a key
// until the next source keyframe (f.Key), which is a key and arms it, since
// the child can only start decoding at a source keyframe. Armed, a frame is
// a key when its PTS is at least the last key's PTS + interval, so a later
// frame of smaller PTS (a B-frame) never becomes one. It is used by the
// router, on the Run goroutine only.
type grid struct {
	interval int64 // 90 kHz ticks; 0: the source's keyframes
	last     int64 // PTS of the last key
	armed    bool
}

// key reports whether the rendition keyframe falls on f, a frame of the
// main video track, and records it. It must be called once per frame, in
// decode order.
func (g *grid) key(f media.Frame) bool {
	switch {
	case g.interval <= 0:
		return f.Key
	case !g.armed:
		if !f.Key {
			return false
		}
		g.armed = true
	case f.PTS < g.last+g.interval:
		return false
	}
	g.last = f.PTS
	return true
}

// reset disarms the grid: at a new rendition epoch, and where the router
// starts feeding a child from K.
func (g *grid) reset() { g.armed = false }
