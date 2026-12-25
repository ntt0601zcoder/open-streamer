package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// markKinds are the marks that are made by hand.
var markKinds = []string{"clock-start", "stop-clock", "planned-restart"}

// gradeReasons are the reasons of a grade.
var gradeReasons = []string{"host-starved", "gpu-busy", "source-fault", "tool-fault", "by-design", "confirmed"}

// findingID is the form of a finding's ID: the bound, the row or the stream,
// and the hour that it starts in.
var findingID = regexp.MustCompile(`^([a-z0-9-]+)\.[a-z0-9_-]+\.[0-9]{8}T[0-9]{2}(\.cal)?$`)

// mark appends a mark to the ledger of a run.
func (t *tool) mark(_ context.Context, args []string, _, stderr io.Writer) int {
	fs := cliflag.NewFlagSet("mark")
	data := fs.String("data", "", "the data directory `DIR` of the soak")
	kind := fs.String("kind", "", "the `KIND` of the mark: "+strings.Join(markKinds, ", "))
	again := fs.Bool("again", false, "write a clock-start or a stop-clock that loses the hours counted so far")
	if code, ok := parse(fs, args, stderr, "data", "kind"); !ok {
		return code
	}
	if !slices.Contains(markKinds, *kind) {
		return usageOf(stderr, fs.Name(), "-kind must be one of "+strings.Join(markKinds, ", "))
	}
	if !*again {
		if err := keepsHours(*data, *kind); err != nil {
			return fail(stderr, err)
		}
	}
	m := soak.Mark{Kind: soak.MarkKind(*kind)}
	if m.Kind == "clock-start" {
		m.BoundsHash = soak.BoundsHash()
	}
	return appendMark(*data, m, stderr)
}

// keepsHours refuses a mark that takes counted hours away, since no mark can
// be taken back: a clock-start or a run-start on a clock that has started,
// unless a stop-clock ended it, and a stop-clock on one that counts. It judges the
// run for that, which takes as long as a report does.
func keepsHours(data, kind string) error {
	if kind == "planned-restart" {
		return nil
	}
	if _, _, err := soak.LastRunStart(data); err != nil {
		return nil //nolint:nilerr // appendMark says what is wrong
	}
	j, err := judged(data)
	if err != nil {
		return err
	}
	c := j.Clock()
	switch {
	case c.Start.IsZero():
		return nil
	case kind != "stop-clock" && slices.Contains(c.StoppedBy, "stop-clock"):
		return nil
	case kind == "stop-clock" && c.Stopped:
		return nil
	}
	return fmt.Errorf("mark: a %s now loses the %.1f hours that the clock has counted, for good: -again writes it all the same",
		kind, c.Counted.Hours())
}

// grade appends the grade of a finding to the ledger of a run.
func (t *tool) grade(_ context.Context, args []string, _, stderr io.Writer) int {
	fs := cliflag.NewFlagSet("grade")
	data := fs.String("data", "", "the data directory `DIR` of the soak")
	finding := fs.String("finding", "", "the `ID` of the finding, as a report shows it")
	severity := fs.String("severity", "", "the `SEVERITY` that it has from now on: none, S3, S2 or S1")
	reason := fs.String("reason", "", "the `REASON`: "+strings.Join(gradeReasons, ", "))
	if code, ok := parse(fs, args, stderr, "data", "finding", "severity", "reason"); !ok {
		return code
	}
	id := findingID.FindStringSubmatch(*finding)
	if id == nil {
		return usageOf(stderr, fs.Name(), "-finding must be the ID of a finding, as a report shows it")
	}
	if _, ok := soak.BoundByID(id[1]); !ok {
		return usageOf(stderr, fs.Name(), "-finding names no bound of the soak")
	}
	sev, err := soak.ParseSeverity(*severity)
	if err != nil {
		return usageOf(stderr, fs.Name(), "-severity must be none, S3, S2 or S1")
	}
	if !slices.Contains(gradeReasons, *reason) {
		return usageOf(stderr, fs.Name(), "-reason must be one of "+strings.Join(gradeReasons, ", "))
	}
	return appendMark(*data, soak.Mark{Kind: "grade", Finding: *finding, Severity: sev, Reason: *reason}, stderr)
}

// appendMark writes a mark of now into the ledger, which must hold a run.
func appendMark(data string, m soak.Mark, stderr io.Writer) int {
	p, err := soak.LoadPlan(data)
	if err != nil {
		return fail(stderr, err)
	}
	g, err := guardOf(data, p)
	if err != nil {
		return fail(stderr, err)
	}
	if _, _, err := soak.LastRunStart(data); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = errors.New("mark the ledger: no run has started: ossoak run starts one")
		}
		return fail(stderr, err)
	}
	m.At = time.Now().Round(0).UTC()
	if err := soak.AppendMark(data, g, m); err != nil {
		return fail(stderr, err)
	}
	return 0
}

// usageOf prints a usage error of a subcommand and returns the exit code.
func usageOf(stderr io.Writer, subcommand, msg string) int {
	_, _ = fmt.Fprintf(stderr, "ossoak: usage: %s (ossoak %s -h says more)\n", msg, subcommand)
	return 2
}
