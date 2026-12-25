package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/control"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
)

// codeWatchdog is the exit code of a run whose heartbeat stopped, on which
// systemd starts it again.
const codeWatchdog = 3

// runSoak runs the soak until ctx ends.
func (t *tool) runSoak(ctx context.Context, args []string, _, stderr io.Writer) int {
	fs := cliflag.NewFlagSet("run")
	data := fs.String("data", "", "the data directory `DIR` of the soak")
	newRun := fs.Bool("new-run", false, "write the start mark of another run and exit; start the run itself without this flag")
	again := fs.Bool("again", false, "with -new-run: lose the hours that the clock of the run before has counted")
	rehearse := fs.Bool("rehearse", false, "run every row once first")
	unit := fs.String("unit", "openstreamer", "the systemd unit `NAME` of the server")
	userUnit := fs.Bool("user-unit", false, "-unit is a unit of the user's own manager")
	if code, ok := parse(fs, args, stderr, "data", "unit"); !ok {
		return code
	}
	p, err := soak.LoadPlan(*data)
	if err != nil {
		return fail(stderr, err)
	}
	if *newRun && !*again {
		if err := keepsHours(*data, "run-start"); err != nil {
			return fail(stderr, err)
		}
	}
	client, err := trusting(*data)
	if err != nil {
		return fail(stderr, err)
	}
	err = t.orchestrate(ctx, *data, *newRun, control.Deps{
		Runner: load.Docker(t.docker), Docker: t.docker, Exec: t.exec, HTTP: client,
		Unit: *unit, UserUnit: *userUnit, DiskPath: p.Layout.StateDir, Speed: 1, Rehearse: *rehearse,
	})
	if err == nil {
		return 0
	}
	guarded(*data, p, stderr, "ossoak: "+err.Error())
	if errors.Is(err, control.ErrWatchdog) {
		return codeWatchdog
	}
	return 1
}

// trusting returns a client that trusts the CA of the data directory, and
// nothing else.
func trusting(data string) (*http.Client, error) {
	ca, err := os.ReadFile(filepath.Join(data, "tls", "ca.pem"))
	if err != nil {
		return nil, fmt.Errorf("run: read tls/ca.pem: %w", cause(err))
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("run: tls/ca.pem holds no certificate")
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}, nil
}

// guarded prints the last line of a run, which the journal keeps, as the run
// itself prints its lines: past the guard, or as a guard record.
func guarded(data string, p soak.Plan, stderr io.Writer, line string) {
	g, err := guardOf(data, p)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "ossoak:", err) // the run failed on the same
		return
	}
	control.PrintLog(stderr, g, func(r soak.Record) {
		if l, err := soak.OpenLedger(data, g, nil); err == nil {
			_ = l.Write(r)
			_ = l.Close()
		}
	}, line)
}

// guardOf is the guard of a data directory: of its secrets, and of the paths
// that its server is installed in.
func guardOf(data string, p soak.Plan) (*soak.Guard, error) {
	s, err := soak.LoadSecrets(data)
	if err != nil {
		return nil, err
	}
	return soak.NewGuard(p.GuardPaths(), s.List()...), nil
}
