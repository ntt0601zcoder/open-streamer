// Command e2etool applies the M6t map to internal/e2e and proves the result:
// check, rename, move, audit and runs. It is removed when M6t closes.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

func main() {
	code, err := run(os.Args[1:], os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2etool:", err)
	}
	os.Exit(code)
}

const usage = `usage: e2etool <command> [flags]
  check  -map MAP -dir DIR [-repo ROOT] [-extra NAME,...]
  rename -map MAP -dir DIR | -map MAP -text FILE...
  move   -map MAP -dir DIR -to F1,F2,...
  audit  -map MAP -base DIR -head DIR [-partial] [-allow-new F,...] -out DIR
  runs   -base A.out,... -head C.out,... -base-json A.json,... -head-json C.json,...`

var errUsage = errors.New(usage)

func list(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// run executes one command and returns the exit code.
func run(args []string, stdout io.Writer) (int, error) {
	if len(args) == 0 {
		return 2, errUsage
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mapPath := fs.String("map", "", "the map TSV")
	dir := fs.String("dir", "", "the package directory")
	switch args[0] {
	case "check":
		repo := fs.String("repo", "", "the repository root")
		extra := fs.String("extra", "", "more new Test names")
		if err := fs.Parse(args[1:]); err != nil || *mapPath == "" || *dir == "" {
			return 2, errUsage
		}
		m, err := LoadMap(*mapPath)
		if err != nil {
			return 1, err
		}
		s, err := Check(m, *dir, CheckOptions{Repo: *repo, Extra: list(*extra)})
		if err != nil {
			return 1, err
		}
		fmt.Fprintln(stdout, s)
		return 0, nil
	case "rename":
		text := fs.Bool("text", false, "rename prose files given as arguments")
		if err := fs.Parse(args[1:]); err != nil || *mapPath == "" || (*dir == "") == !*text {
			return 2, errUsage
		}
		m, err := LoadMap(*mapPath)
		if err != nil {
			return 1, err
		}
		if *text {
			return exit(RenameTextFiles(m, fs.Args()))
		}
		return exit(RenameDir(m, *dir))
	case "move":
		to := fs.String("to", "", "target files")
		if err := fs.Parse(args[1:]); err != nil || *mapPath == "" || *dir == "" || *to == "" {
			return 2, errUsage
		}
		m, err := LoadMap(*mapPath)
		if err != nil {
			return 1, err
		}
		return exit(Move(m, *dir, list(*to)))
	case "audit":
		base := fs.String("base", "", "the base package directory")
		head := fs.String("head", "", "the head package directory")
		out := fs.String("out", "", "the output directory")
		partial := fs.Bool("partial", false, "a unit may still be in its old file")
		allow := fs.String("allow-new", "", "files whose units are new")
		if err := fs.Parse(args[1:]); err != nil || *mapPath == "" || *base == "" || *head == "" || *out == "" {
			return 2, errUsage
		}
		m, err := LoadMap(*mapPath)
		if err != nil {
			return 1, err
		}
		ok, err := Audit(m, AuditOptions{Base: *base, Head: *head, Out: *out, Partial: *partial, AllowNew: list(*allow)}, stdout)
		if err != nil {
			return 1, err
		}
		if !ok {
			return 1, nil
		}
		return 0, nil
	case "runs":
		base := fs.String("base", "", "base cover profiles")
		head := fs.String("head", "", "head cover profiles")
		baseJSON := fs.String("base-json", "", "base test2json streams")
		headJSON := fs.String("head-json", "", "head test2json streams")
		if err := fs.Parse(args[1:]); err != nil {
			return 2, errUsage
		}
		ok, err := Runs(RunsOptions{Base: list(*base), Head: list(*head), BaseJSON: list(*baseJSON), HeadJSON: list(*headJSON)}, stdout)
		if err != nil {
			return 1, err
		}
		if !ok {
			return 1, nil
		}
		return 0, nil
	}
	return 2, errUsage
}

func exit(err error) (int, error) {
	if err != nil {
		return 1, err
	}
	return 0, nil
}
