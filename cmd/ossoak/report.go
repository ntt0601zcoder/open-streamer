package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// report judges the ledger, prints the report of one day and keeps it in the
// data directory. It needs no secret: a run whose secrets were deleted is
// still read.
func (t *tool) report(_ context.Context, args []string, stdout, stderr io.Writer) int {
	fset := cliflag.NewFlagSet("report")
	data := fset.String("data", "", "the data directory `DIR` of the soak")
	day := fset.Int("day", -1, "the counted day `N`: 0 is the time before clock-start; without it the day that runs now")
	if code, ok := parse(fset, args, stderr, "data"); !ok {
		return code
	}
	if *day < -1 {
		return usageOf(stderr, fset.Name(), "-day must be 0 or more")
	}
	j, err := judged(*data)
	if err != nil {
		return fail(stderr, err)
	}
	name, now := "now.md", runningDay(j.Clock())
	switch {
	case *day > now:
		return fail(stderr, errors.New("report: the run has not come to that day"))
	case *day >= 0:
		name, now = "day-"+strconv.Itoa(*day)+".md", *day
	}
	text, worst := soak.DailyReport(j, now)
	dir := filepath.Join(*data, "reports")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fail(stderr, fmt.Errorf("report: make the directory reports: %w", cause(err)))
	}
	if err := os.WriteFile(filepath.Join(dir, name), text, 0o600); err != nil {
		return fail(stderr, fmt.Errorf("report: write %s: %w", name, cause(err)))
	}
	_, _ = stdout.Write(text)
	if worst >= soak.S2 {
		return 1
	}
	return 0
}

// judged is a fresh judge of the ledger's last run.
func judged(data string) (*soak.Judge, error) {
	p, err := soak.LoadPlan(data)
	if err != nil {
		return nil, err
	}
	return soak.Rejudge(data, p)
}

// runningDay is the counted day that runs now, as the reports count: a day of
// under 2 hours is part of the one before.
func runningDay(c soak.Clock) int {
	const day, least = 24 * time.Hour, 2 * time.Hour
	if c.Start.IsZero() {
		return 0
	}
	n := int(c.Counted / day)
	if n == 0 || c.Counted%day >= least {
		n++
	}
	return n
}

// measureFile is what uninstall.sh --measure printed.
const measureFile = "uninstall.txt"

// verdict judges the ledger, and prints whether the run passed and what is
// missing.
func (t *tool) verdict(_ context.Context, args []string, stdout, stderr io.Writer) int {
	fset := cliflag.NewFlagSet("verdict")
	data := fset.String("data", "", "the data directory `DIR` of the soak")
	at := fset.String("stage", "final", "the `STAGE` that is asked for: final, before-restart or before-uninstall")
	if code, ok := parse(fset, args, stderr, "data"); !ok {
		return code
	}
	stage, err := soak.ParseStage(*at)
	if err != nil {
		return usageOf(stderr, fset.Name(), "-stage must be final, before-restart or before-uninstall")
	}
	var measure *soak.Uninstall
	switch b, err := os.ReadFile(filepath.Join(*data, measureFile)); {
	case err == nil:
		u, err := soak.ParseUninstall(b)
		if err != nil {
			return usageOf(stderr, fset.Name(), measureFile+": "+err.Error())
		}
		measure = &u
	case !errors.Is(err, fs.ErrNotExist):
		return fail(stderr, fmt.Errorf("verdict: read %s: %w", measureFile, cause(err)))
	}
	v, text, err := t.judge(*data, measure)
	if err != nil {
		return fail(stderr, err)
	}
	_, _ = stdout.Write(text)
	if !v.Go(stage) {
		return 1
	}
	return 0
}

// finalVerdict is the verdict on the ledger's last run, with the measure
// when there is one.
func finalVerdict(data string, measure *soak.Uninstall) (soak.Verdict, []byte, error) {
	j, err := judged(data)
	if err != nil {
		return soak.Verdict{}, nil, err
	}
	v, text := soak.FinalVerdict(j, measure)
	return v, text, nil
}
