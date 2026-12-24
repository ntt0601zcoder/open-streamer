package load

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// hashLabel is the label that holds a detached container's Spec.Hash.
	hashLabel = "osv2.soak.spec"
	// dockerLimit bounds a docker command that only asks or tells.
	dockerLimit = time.Minute
	// goneLimit is how long a removed container may still be listed.
	goneLimit = 15 * time.Second
)

// Docker runs specs in containers with the docker client bin, each named
// Prefix and the spec's name, on the host's network and as the user of this
// process. With Detach it adopts the running container of that name when its
// label is the spec's hash; otherwise it first removes any container of that
// name.
func Docker(bin string) Runner { return docker{bin} }

type docker struct{ bin string }

// Start runs s, or adopts it.
func (d docker) Start(ctx context.Context, s Spec) (Proc, error) {
	if s.Detach && (s.KeepStdout || s.CountStderr) {
		return nil, fmt.Errorf("load: start %s: a detached container's output is dropped", s.Name)
	}
	for _, m := range s.Mounts {
		// Docker takes a relative path for the name of a volume.
		if !filepath.IsAbs(m.Host) {
			return nil, fmt.Errorf("load: start %s: a mount's path is relative", s.Name)
		}
	}
	name := Prefix + s.Name
	hash := ""
	if s.Detach {
		var err error
		if hash, err = s.Hash(); err != nil {
			return nil, err
		}
	}
	there, err := d.list(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range there {
		if c.name != name {
			continue
		}
		if s.Detach && c.is(hash) {
			return d.follow(ctx, s, true)
		}
		if err := d.remove(ctx, name); err != nil {
			return nil, err
		}
	}
	args := runArgs(s, hash, os.Getuid(), os.Getgid())
	if s.Detach {
		if _, err := d.output(ctx, args...); err != nil {
			return nil, err
		}
		return d.follow(ctx, s, false)
	}
	stop := func(ctx context.Context) error {
		_, err := d.output(ctx, stopArgs(name)...)
		return err
	}
	cmd := exec.CommandContext(ctx, d.bin, args...) //nolint:gosec // the caller's docker, with the specs of this package
	// Killing the client would leave the container behind.
	cmd.Cancel = func() error {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopLimit)
		defer cancel()
		if stop(sctx) != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = stopLimit
	p := &proc{stop: stop}
	if err := p.attach(s, cmd); err != nil {
		return nil, err
	}
	return p, nil
}

func stopArgs(name string) []string {
	return []string{"stop", "-t", strconv.Itoa(int(stopGrace.Seconds())), name}
}

// runArgs is the docker command line of s.
func runArgs(s Spec, hash string, uid, gid int) []string {
	args := []string{"run"}
	if s.Detach {
		args = append(args, "-d", "--label", hashLabel+"="+hash)
	}
	args = append(args,
		"--rm", "--name", Prefix+s.Name, "--network", "host", "--pull", "never", "--log-driver", "none",
		"-u", strconv.Itoa(uid)+":"+strconv.Itoa(gid))
	if s.Entrypoint != "" {
		args = append(args, "--entrypoint", s.Entrypoint)
	}
	for _, m := range s.Mounts {
		v := m.Host + ":" + m.Container
		if m.ReadOnly {
			v += ":ro"
		}
		args = append(args, "-v", v)
	}
	return append(append(args, s.Image), s.Args...)
}

// output runs the docker client to its end and returns what it printed. What
// it says on stderr may name a path or an argument, so an error leaves it
// out.
func (d docker) output(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, dockerLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.bin, args...) //nolint:gosec // as in Start
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("load: docker %s: %w", args[0], bare(err))
	}
	return out.Bytes(), nil
}

// follow is the Proc of the running, detached container of s. One that is
// adopted ran before, so it is an error when its start cannot be read.
func (d docker) follow(ctx context.Context, s Spec, adopted bool) (Proc, error) {
	name := Prefix + s.Name
	started, err := d.startedAt(ctx, name)
	switch {
	case err == nil:
	case adopted || ctx.Err() != nil:
		return nil, err
	default:
		// It ended at once and is removed. That it started and ended is for
		// whoever waits.
		started = time.Now()
	}
	p := &proc{started: started, adopted: adopted, done: make(chan struct{})}
	p.stop = func(ctx context.Context) error {
		_, err := d.output(ctx, stopArgs(name)...)
		return err
	}
	go func() {
		defer close(p.done)
		p.err = d.wait(ctx, name)
	}()
	return p, nil
}

// wait returns once the container has ended, or with ctx.
func (d docker) wait(ctx context.Context, name string) error {
	for {
		cmd := exec.CommandContext(ctx, d.bin, "wait", name) //nolint:gosec // as in Start
		out, err := cmd.Output()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			if code := strings.TrimSpace(string(out)); code != "0" {
				return errors.New("load: " + strings.TrimPrefix(name, Prefix) + ": exit status " + exitCode(code))
			}
			return nil
		}
		// The client was killed, or the container is gone. A service that is
		// stopped has every process of it signalled, this client before ctx
		// ends perhaps, and that is no exit of the source.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		there, err := d.list(ctx)
		if err != nil {
			continue // nobody knows: only a list that was read shows an end
		}
		if !slices.ContainsFunc(there, func(c container) bool { return c.name == name && c.running }) {
			return errors.New("load: " + strings.TrimPrefix(name, Prefix) + ": the container is gone")
		}
	}
}

// exitCode is what docker wait printed when it is a number.
func exitCode(text string) string {
	if _, err := strconv.Atoi(text); err != nil {
		return "unknown"
	}
	return text
}

func (d docker) startedAt(ctx context.Context, name string) (time.Time, error) {
	out, err := d.output(ctx, "inspect", "-f", "{{.State.StartedAt}}", name)
	if err != nil {
		return time.Time{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(out)))
	if err != nil {
		return time.Time{}, errors.New("load: docker inspect: a start that is no time")
	}
	return at, nil
}
