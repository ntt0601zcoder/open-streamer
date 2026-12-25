// Command osci runs the test suite in shards, as CI does, merges their
// coverage profiles, and collects the licence notices of a release's Go code.
//
//	osci test SHARD PROFILE      run one shard and write its coverage profile
//	osci merge OUT PROFILE...    add the profiles up into OUT
//	osci notices OUT PROGRAM...  write the licences of the Go code in PROGRAMs
//
// The shard e2e-I-of-N is part I of the N parts of internal/e2e's tests,
// soak-I-of-N is part I of the N parts of internal/soak and the packages below
// it, and packages-I-of-N is part I of the N parts of every other package of
// the module. The parts are dealt out from go list and go test -list,
// so a new package or test is in exactly one of them, and nobody keeps a list.
// An empty shard is an error: go test runs every test for an empty -run
// pattern, and passes when a pattern matches none. test runs in the
// repository's root.
//
// notices reads which modules a program holds from the build information
// inside it, and takes their licences from the module cache and Go's from the
// toolchain, so nothing keeps a list; it fails when one has none. OUT is a new
// directory. scripts/release/build.sh runs it for every archive, in the
// repository's root.
//
// make test-shard runs test; the shards are the matrix of the job test-shard
// of .github/workflows/ci.yml.
//
// Exit codes: 0, 1 for a failure, 2 for a call that is not understood. An
// error never quotes an argument, which may be a host path.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
)

const usageText = `usage: osci test SHARD PROFILE
       osci merge OUT PROFILE...
       osci notices OUT PROGRAM...

test runs one shard of the test suite in the repository's root, with the race
detector, in random order, and writes its coverage profile to PROFILE.
  SHARD  packages-I-of-N: part I, from 1, of the N parts of every package of
                          no other shard
         soak-I-of-N:     part I, from 1, of the N parts of internal/soak and
                          the packages below it
         e2e-I-of-N:      part I, from 1, of the N parts of internal/e2e's tests

merge adds the coverage profiles up, block by block, and writes the sum to OUT.

notices writes the licence texts of the Go modules linked into the PROGRAMs, and
Go's own, into the new directory OUT. It runs in the repository's root, and
fails when a module has no licence.
`

// commands names the commands, for a usage error.
const commands = "test, merge or notices"

// shardTimeout is go test's -timeout for each package of a shard: a CI shard
// takes well under half of it.
const shardTimeout = "20m"

// goCommand runs the go command with args and its stdout, with env added to
// the environment.
type goCommand func(ctx context.Context, stdout io.Writer, env []string, args ...string) error

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, runGo, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// runGo is the go command on PATH, in the working directory. When ctx ends,
// it is interrupted, so that it stops the tests it started.
func runGo(ctx context.Context, stdout io.Writer, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Stdout, cmd.Stderr = stdout, os.Stderr
	cmd.Env = append(os.Environ(), env...)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	return cmd.Run()
}

// run runs the command line args and returns the exit code.
func run(ctx context.Context, goCmd goCommand, args []string, stdout, stderr io.Writer) int {
	usage := func(msg string) int {
		_, _ = fmt.Fprintf(stderr, "osci: usage: %s (osci -h says more)\n", msg)
		return 2
	}
	// No command takes a flag: this set answers -h and refuses the rest.
	fset := cliflag.NewFlagSet("osci")
	if err := cliflag.Parse(fset, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stderr, usageText)
			return 0
		}
		return usage("want " + commands + ", and no flag")
	}
	args = fset.Args()
	if len(args) == 0 {
		return usage("a command is required: " + commands)
	}
	var err error
	switch args[0] {
	case "test":
		if len(args) != 3 || args[2] == "" {
			return usage("test takes a shard and a profile")
		}
		s, ok := parseShard(args[1])
		if !ok {
			return usage("test: the shard is packages-I-of-N, soak-I-of-N or e2e-I-of-N, with I from 1 to N")
		}
		if err = runShard(ctx, goCmd, s, args[2], stdout); err != nil {
			err = fmt.Errorf("osci: test %s: %w", s, err)
		}
	case "merge":
		if len(args) < 3 {
			return usage("merge takes the output and at least one profile")
		}
		err = merge(args[1], args[2:], stdout)
	case "notices":
		if len(args) < 3 || args[1] == "" {
			return usage("notices takes the output and at least one program")
		}
		err = notices(ctx, goCmd, args[1], args[2:], stdout)
	default:
		return usage("unknown command: want " + commands)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// runShard runs the tests of s and writes their coverage profile to out.
func runShard(ctx context.Context, goCmd goCommand, s shard, out string, stdout io.Writer) error {
	args := []string{"test", "-race", "-shuffle=on", "-count=1", "-timeout=" + shardTimeout, "-coverprofile=" + out}
	if s.set != setE2E {
		all, err := listPackages(ctx, goCmd, s.set)
		if err != nil {
			return fmt.Errorf("go list: %w", err)
		}
		pkgs, err := s.pick(all)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "osci: %s: %d of %d packages\n", s, len(pkgs), len(all))
		args = append(args, pkgs...)
	} else {
		all, err := listTests(ctx, goCmd)
		if err != nil {
			return fmt.Errorf("go test -list: %w", err)
		}
		tests, err := s.pick(all)
		if err != nil {
			return err
		}
		pattern, err := runPattern(tests)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "osci: %s: %d of %d tests\n", s, len(tests), len(all))
		args = append(args, "-run", pattern, "./"+e2ePackage)
	}
	if err := goCmd(ctx, stdout, nil, args...); err != nil {
		return fmt.Errorf("go test: %w", err)
	}
	return nil
}

// listPackages lists the packages of a set.
func listPackages(ctx context.Context, goCmd goCommand, set string) ([]string, error) {
	var out bytes.Buffer
	if err := goCmd(ctx, &out, nil, "list", "./..."); err != nil {
		return nil, err
	}
	return packagesOf(set, out.String())
}

// listTests lists the tests of e2ePackage, in the order of go test -list. The
// listing is built with -race as the run is, so that both see the same files.
func listTests(ctx context.Context, goCmd goCommand) ([]string, error) {
	var out bytes.Buffer
	if err := goCmd(ctx, &out, nil, "test", "-race", "-list", ".", "./"+e2ePackage); err != nil {
		// What go printed says why the package does not build.
		return nil, fmt.Errorf("%w\n%s", err, strings.TrimSpace(out.String()))
	}
	return parseTests(out.String())
}

// merge writes the sum of the profiles to out, once it has read them all. An
// error names a profile by its place on the command line.
func merge(out string, profiles []string, stdout io.Writer) error {
	sum := newProfile()
	for i, name := range profiles {
		if err := addFile(sum, name); err != nil {
			return fmt.Errorf("osci: merge: profile %d: %w", i+1, pathless(err))
		}
	}
	var text bytes.Buffer
	if err := sum.write(&text); err != nil {
		return fmt.Errorf("osci: merge: %w", err)
	}
	if err := os.WriteFile(out, text.Bytes(), 0o600); err != nil {
		return fmt.Errorf("osci: merge: the output cannot be written: %w", pathless(err))
	}
	_, _ = fmt.Fprintf(stdout, "osci: merged %d profiles: %d blocks\n", len(profiles), len(sum.order))
	return nil
}

func addFile(sum *profile, name string) error {
	f, err := os.Open(name) //nolint:gosec // the caller names its own profiles
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return sum.add(f)
}

// pathless is err without the path an *os.PathError carries.
func pathless(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
