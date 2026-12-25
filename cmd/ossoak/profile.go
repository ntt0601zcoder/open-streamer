package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/control"
)

// profileLimit bounds the two requests of profile.
const profileLimit = 2 * time.Minute

// profile saves a heap profile of the server and the stacks of its
// goroutines, as its editor, and prints the names of the two files.
func (t *tool) profile(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := cliflag.NewFlagSet("profile")
	data := fs.String("data", "", "the data directory `DIR` of the soak")
	if code, ok := parse(fs, args, stderr, "data"); !ok {
		return code
	}
	names, err := saveProfiles(ctx, *data, time.Now().UTC())
	if err != nil {
		return fail(stderr, err)
	}
	for _, name := range names {
		_, _ = fmt.Fprintln(stdout, name)
	}
	return 0
}

// saveProfiles writes the two files, or none, below profiles in the data
// directory.
func saveProfiles(ctx context.Context, data string, now time.Time) ([]string, error) {
	p, err := soak.LoadPlan(data)
	if err != nil {
		return nil, err
	}
	s, err := soak.LoadSecrets(data)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, profileLimit)
	defer cancel()
	c := control.NewClient("http://"+net.JoinHostPort(p.APIHost, strconv.Itoa(p.Ports.API)), s.Editor)
	stamp := now.Format("20060102T150405Z")
	var names []string
	var bodies [][]byte
	for _, f := range []struct{ name, path string }{
		{"heap-" + stamp + ".pb.gz", "/debug/pprof/heap"},
		{"goroutine-" + stamp + ".txt", "/debug/pprof/goroutine?debug=2"},
	} {
		status, body, err := c.Get(ctx, f.path)
		if err != nil {
			var ae *control.APIError
			if errors.As(err, &ae) {
				return nil, errors.New("profile: the server did not answer: " + ae.Kind)
			}
			return nil, errors.New("profile: the server did not answer")
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("profile: the server answered with the status %d", status)
		}
		names, bodies = append(names, f.name), append(bodies, body)
	}
	dir := filepath.Join(data, "profiles")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("profile: make the directory profiles: %w", cause(err))
	}
	for i, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), bodies[i], 0o600); err != nil {
			return nil, fmt.Errorf("profile: write %s: %w", name, cause(err))
		}
	}
	return names, nil
}
