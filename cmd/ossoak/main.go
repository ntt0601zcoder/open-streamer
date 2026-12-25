// Command ossoak runs the soak of a released server: its load, its readings
// and its verdict (M7).
//
//	ossoak init -data DIR -version VERSION [flags]      make the data directory
//	ossoak release -data DIR -archive FILE -sums FILE   check a release archive, unpack it
//	ossoak preflight -data DIR                          check the host before the soak
//	ossoak run -data DIR [flags]                        run the soak
//	ossoak mark -data DIR -kind KIND                    start or stop the clock, announce a restart
//	ossoak grade -data DIR -finding ID [flags]          grade a finding
//	ossoak report -data DIR [-day N]                    judge the run, report one day
//	ossoak verdict -data DIR [-stage STAGE]             judge the run, say whether it passed
//	ossoak profile -data DIR                            save the server's profiles
//	ossoak stop                                         remove the soak's containers
//
// DIR is the data directory of one soak, which holds its plan.
//
// Exit codes: 0, 1 for a failure, a check that failed or a verdict that is no
// pass, 2 for a command line that is not understood, 3 for a run whose
// heartbeat stopped. A message names a flag, a file of the data directory or
// a step, never a value or a path.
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

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/control"
)

const usageText = `usage: ossoak init -data DIR -version VERSION [-run ladders|protocols] [-api IP] [-nvenc] [-source-height N] [-layout-root DIR]
       ossoak release -data DIR -archive FILE -sums FILE
       ossoak preflight -data DIR
       ossoak run -data DIR [-new-run [-again]] [-rehearse] [-unit NAME] [-user-unit]
       ossoak mark -data DIR -kind clock-start|stop-clock|planned-restart [-again]
       ossoak grade -data DIR -finding ID -severity none|S3|S2|S1 -reason REASON
       ossoak report -data DIR [-day N]
       ossoak verdict -data DIR [-stage final|before-restart|before-uninstall]
       ossoak profile -data DIR
       ossoak stop

init makes the data directory DIR of a soak: its secrets, its configs and its
plan.

release checks a release archive against its SHA256SUMS, unpacks it into the
data directory, and records its version in the plan.

preflight checks that this host can run the soak, one line a check.

run runs the load, the players, the scheduled operations and the live judge
until it is stopped. Started again, it goes on with the same run. With -new-run
it marks the start of another run and exits.

mark starts or stops the clock of a run, or says that the server is about to
be restarted. It takes no counted hour away without -again. grade gives a
finding its severity, with a reason.

report judges the run and writes the report of one day. verdict says whether
the run passed, and what is missing.

profile saves a heap profile and the goroutines of the server. stop removes
the containers of the soak.

ossoak SUBCOMMAND -h lists the flags of one.
`

// subcommands names the subcommands, for a usage error.
const subcommands = "init, release, preflight, run, mark, grade, report, verdict, profile or stop"

// commandTimeout bounds each program that ossoak runs and waits for.
const commandTimeout = 30 * time.Second

// tool is what the subcommands reach the host through; a test replaces it.
type tool struct {
	exec       func(ctx context.Context, name string, args ...string) ([]byte, error)
	lookupUser func(name string) error
	sleep      func(ctx context.Context, d time.Duration) error
	root       string // where the host's /proc, /sys and install are
	docker     string // the docker client

	orchestrate func(ctx context.Context, dir string, newRun bool, d control.Deps) error
	judge       func(data string, measure *soak.Uninstall) (soak.Verdict, []byte, error)
}

func newTool() *tool {
	return &tool{
		exec: runCommand, lookupUser: lookupUser, sleep: sleep, root: "/", docker: "docker",
		orchestrate: control.Orchestrate, judge: finalVerdict,
	}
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
	case "init":
		return t.initSoak(ctx, args[1:], stdout, stderr)
	case "release":
		return t.release(ctx, args[1:], stdout, stderr)
	case "preflight":
		return t.preflight(ctx, args[1:], stdout, stderr)
	case "run":
		return t.runSoak(ctx, args[1:], stdout, stderr)
	case "mark":
		return t.mark(ctx, args[1:], stdout, stderr)
	case "grade":
		return t.grade(ctx, args[1:], stdout, stderr)
	case "report":
		return t.report(ctx, args[1:], stdout, stderr)
	case "verdict":
		return t.verdict(ctx, args[1:], stdout, stderr)
	case "profile":
		return t.profile(ctx, args[1:], stdout, stderr)
	case "stop":
		return t.stop(ctx, args[1:], stdout, stderr)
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
