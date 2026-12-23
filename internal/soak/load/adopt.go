package load

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// container is one line of docker ps.
type container struct {
	name, hash string
	running    bool
}

// is reports whether c can be adopted for a spec with that hash.
func (c container) is(hash string) bool { return c.running && c.hash == hash }

// list is every container of the soak, those that have ended included.
func (d docker) list(ctx context.Context) ([]container, error) {
	out, err := d.output(ctx, "ps", "-a", "--filter", "name=^"+Prefix,
		"--format", `{{.Names}} {{.Label "`+hashLabel+`"}} {{.State}}`)
	if err != nil {
		return nil, err
	}
	var cs []container
	for line := range strings.Lines(string(out)) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), " ")
		// The prefix is checked here too: what is removed hangs on it.
		if len(f) == 3 && strings.HasPrefix(f[0], Prefix) {
			cs = append(cs, container{name: f[0], hash: f[1], running: f[2] == "running"})
		}
	}
	return cs, nil
}

// remove kills and removes containers, and returns once none is listed: one
// that has ended is still there until its own --rm is done with it.
func (d docker) remove(ctx context.Context, names ...string) error {
	if len(names) == 0 {
		return nil
	}
	_, rmErr := d.output(ctx, append([]string{"rm", "-f"}, names...)...)
	limit := time.NewTimer(goneLimit)
	defer limit.Stop()
	for {
		there, err := d.list(ctx)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(there, func(c container) bool { return slices.Contains(names, c.name) }) {
			return nil
		}
		// One that would not go keeps its error; a removal in progress is an
		// error of rm too, and the container goes by itself.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-limit.C:
			if rmErr != nil {
				return rmErr
			}
			return errors.New("load: docker rm: a container is still there")
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Reconcile removes every container of the soak but the running ones that
// are a spec of keep with its hash: a changed spec, and what a crash left
// behind. It returns how many.
func Reconcile(ctx context.Context, dockerBin string, keep []Spec) (removed int, err error) {
	hashes := map[string]string{}
	for _, s := range keep {
		h, err := s.Hash()
		if err != nil {
			return 0, err
		}
		hashes[Prefix+s.Name] = h
	}
	return docker{dockerBin}.removeUnless(ctx, func(c container) bool {
		h, ok := hashes[c.name]
		return ok && c.is(h)
	})
}

// StopAll removes every container of the soak, the detached ones included,
// and returns how many.
func StopAll(ctx context.Context, dockerBin string) (int, error) {
	return docker{dockerBin}.removeUnless(ctx, func(container) bool { return false })
}

func (d docker) removeUnless(ctx context.Context, kept func(container) bool) (int, error) {
	there, err := d.list(ctx)
	if err != nil {
		return 0, err
	}
	var names []string
	for _, c := range there {
		if !kept(c) {
			names = append(names, c.name)
		}
	}
	if err := d.remove(ctx, names...); err != nil {
		return 0, err
	}
	return len(names), nil
}
