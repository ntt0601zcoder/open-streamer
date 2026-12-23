package load

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Host runs the arguments of a spec with the program bin, on the host and
// with no container: the end-to-end test's way. It ignores Image and
// Entrypoint, and refuses a spec with a mount whose two paths differ, since
// the arguments would name a path that is not there. A program that it
// started ends with ctx, a detached one too: nothing could adopt it.
func Host(bin string) Runner { return host{bin} }

type host struct{ bin string }

// Start runs s.
func (h host) Start(ctx context.Context, s Spec) (Proc, error) {
	for _, m := range s.Mounts {
		if m.Host != m.Container {
			return nil, fmt.Errorf("load: start %s: a mount has another path in the container, which needs one", s.Name)
		}
	}
	cmd := exec.CommandContext(ctx, h.bin, s.Args...) //nolint:gosec // the caller's program, with the specs of this package
	p := &proc{stop: func(context.Context) error {
		// The kill comes from here, whatever becomes of Stop's caller.
		timer := time.AfterFunc(stopGrace, func() { _ = cmd.Process.Kill() })
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			timer.Stop()
			return fmt.Errorf("load: stop %s: %w", s.Name, bare(err))
		}
		return nil
	}}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopGrace
	if err := p.attach(s, cmd); err != nil {
		return nil, err
	}
	return p, nil
}
