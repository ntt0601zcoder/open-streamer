package main

import (
	"context"
	"fmt"
	"io"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// initSoak makes the data directory of a soak: its secrets, its configs and
// its plan.
func (t *tool) initSoak(_ context.Context, args []string, stdout, stderr io.Writer) int {
	fs := cliflag.NewFlagSet("init")
	data := fs.String("data", "", "the data directory `DIR` of the soak, which is made")
	version := fs.String("version", "", "the `VERSION` of the server to soak, such as v2.0.2")
	run := fs.String("run", "", "the `RUN` of the soak, ladders or protocols; without it every stream runs, as in the rehearsal")
	api := fs.String("api", "127.0.0.1", "the IP address `IP` that the server's API listens on")
	nvenc := fs.Bool("nvenc", false, "run the ladder on NVENC, and the stream that copies it")
	height := fs.Int("source-height", 360, "the picture height `N` of the sources but the ladder's")
	root := fs.String("layout-root", "", "the directory `DIR` that the server is laid out in, for a rehearsal; without it the install guide's layout")
	if code, ok := parse(fs, args, stderr, "data", "version", "api"); !ok {
		return code
	}
	o := soak.InitOptions{
		Dir: *data, Version: *version, APIHost: *api, NVENC: *nvenc, Layout: soak.InstallLayout(), LayoutRoot: *root,
		Ports: soak.DefaultPorts(), SourceHeight: *height,
	}
	if *run != "" {
		r, ok := soak.RunByID(*run)
		switch {
		case !ok:
			return usageOf(stderr, fs.Name(), "-run must be ladders or protocols")
		case *nvenc && !r.NVENC:
			return usageOf(stderr, fs.Name(), "-nvenc is not for this -run, which has no NVENC ladder")
		}
		o.Without = r.Without
	}
	p, err := soak.Init(o)
	if err != nil {
		return fail(stderr, err)
	}
	_, _ = fmt.Fprintf(stdout, "%d streams\n", len(p.Streams))
	return 0
}
