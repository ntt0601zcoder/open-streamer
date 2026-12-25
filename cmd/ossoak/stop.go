package main

import (
	"context"
	"io"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
)

// stop removes every container of the soak, the sources that outlive a run
// included, and prints how many are left.
func (t *tool) stop(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := cliflag.NewFlagSet("stop")
	if code, ok := parse(fs, args, stderr); !ok {
		return code
	}
	if _, err := load.StopAll(ctx, t.docker); err != nil { // one that would not go is an error
		return fail(stderr, err)
	}
	_, _ = io.WriteString(stdout, "0\n")
	return 0
}
