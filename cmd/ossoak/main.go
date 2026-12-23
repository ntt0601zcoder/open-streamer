// Command ossoak runs the soak of a released server: its load, its readings
// and its verdict (M7).
//
//	ossoak release -data DIR -archive FILE -sums FILE   check a release archive, unpack it
//	ossoak preflight -data DIR                          check the host before the soak
//
// DIR is the data directory of one soak, which holds its plan.
//
// Exit codes: 0, 1 for a failure or a check that failed, 2 for a command line
// that is not understood. A message names a flag, a file of the data
// directory or a step, never a value or a path.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"syscall"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/cliflag"
)

const usageText = `usage: ossoak release -data DIR -archive FILE -sums FILE
       ossoak preflight -data DIR

release checks a release archive against its SHA256SUMS, unpacks it into the
data directory DIR, and records its version in the plan.

preflight checks that this host can run the soak, one line a check.

ossoak SUBCOMMAND -h lists the flags of one.
`

// subcommands names the subcommands, for a usage error.
const subcommands = "release or preflight"

// commandTimeout bounds each program that ossoak runs and waits for.
const commandTimeout = 30 * time.Second

// tool is what the subcommands reach the host through; a test replaces it.
type tool struct {
	exec       func(ctx context.Context, name string, args ...string) ([]byte, error)
	lookupUser func(name string) error
	sleep      func(ctx context.Context, d time.Duration) error
	root       string // where the host's /proc, /sys and install are
}

func newTool() *tool {
	return &tool{exec: runCommand, lookupUser: lookupUser, sleep: sleep, root: "/"}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := newTool().run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run runs the command line args and returns the exit code.
func (t *tool) run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	usage := func(msg string) int {
		_, _ = fmt.Fprintf(stderr, "ossoak: usage: %s (ossoak -h says more)\n", msg)
		return 2
	}
	// Every flag belongs to a subcommand: this set answers -h and refuses
	// the rest.
	fset := cliflag.NewFlagSet("ossoak")
	if err := cliflag.Parse(fset, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stderr, usageText)
			return 0
		}
		return usage("a flag comes after its subcommand: " + subcommands)
	}
	if args = fset.Args(); len(args) == 0 {
		return usage("a subcommand is required: " + subcommands)
	}
	switch args[0] {
	case "release":
		return t.release(ctx, args[1:], stdout, stderr)
	case "preflight":
		return t.preflight(ctx, args[1:], stdout, stderr)
	default:
		return usage("unknown subcommand: want " + subcommands)
	}
}

// parse parses the args of the subcommand that fs is named after. The flags
// named required must have a value, and no argument may follow the flags.
// When it returns false, the subcommand ends with code.
func parse(fs *flag.FlagSet, args []string, stderr io.Writer, required ...string) (code int, ok bool) {
	usage := func(msg string) (int, bool) {
		_, _ = fmt.Fprintf(stderr, "ossoak: usage: %s (ossoak %s -h says more)\n", msg, fs.Name())
		return 2, false
	}
	err := cliflag.Parse(fs, args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		_, _ = fmt.Fprintf(stderr, "usage: ossoak %s, with the flags:\n", fs.Name())
		fs.SetOutput(stderr)
		fs.PrintDefaults()
		return 0, false
	case err != nil:
		return usage(err.Error())
	case fs.NArg() > 0:
		return usage(fs.Name() + " takes no argument after its flags")
	}
	for _, name := range required {
		if fs.Lookup(name).Value.String() == "" {
			return usage("-" + name + " is required")
		}
	}
	return 0, true
}

// fail prints the error that ended a subcommand and returns the exit code.
func fail(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintln(stderr, "ossoak:", err)
	return 1
}

// runCommand runs a program and returns what it prints on stdout. The error
// of one that failed is an *exec.ExitError with its stderr.
func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 5 * time.Second
	return cmd.Output()
}

// lookupUser looks a user of the host up by name.
func lookupUser(name string) error {
	_, err := user.Lookup(name)
	return err
}

// sleep waits for d, or for the end of ctx, whose error it then returns.
func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// cause is the reason of a failed file operation or a program that did not
// start, without the path that the error names.
func cause(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err
	}
	var ee *exec.Error
	if errors.As(err, &ee) {
		return ee.Err
	}
	return err
}
