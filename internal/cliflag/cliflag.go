// Package cliflag parses the command lines of the tools (osdev, osconform,
// osconsolesync, osci) without echoing what the operator typed. The flag
// package's own messages quote the argument they could not parse, which may
// be a host path, a URL with a password or a stream key: its errors are
// replaced by ones that name a flag only when it is one the command defines.
package cliflag

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// The errors Parse returns, besides flag.ErrHelp. None quotes an argument;
// ErrValue and ErrNoValue come wrapped with the name of the flag ("-name: …"),
// which is always one the FlagSet defines.
var (
	ErrUnknown = errors.New("flag provided but not defined")
	ErrSyntax  = errors.New("bad flag syntax")
	ErrValue   = errors.New("invalid value")
	ErrNoValue = errors.New("needs a value")
)

// NewFlagSet returns a FlagSet that returns its errors (flag.ContinueOnError)
// and prints nothing: no message, no usage. Its command prints its own.
func NewFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	return fs
}

// Parse parses args with fs, which must return its errors
// (flag.ContinueOnError, as NewFlagSet's does). Its error is flag.ErrHelp
// for -h or -help when fs defines neither, else one of ErrUnknown,
// ErrSyntax, ErrValue or ErrNoValue: the last two name the flag, nothing
// names a value or an argument fs does not define.
func Parse(fs *flag.FlagSet, args []string) error {
	// Each flag's value is wrapped for the parse, so that a value its Set
	// refuses is pinned to the flag's name without reading the flag
	// package's message, which quotes the value.
	var failed string
	saved := map[string]flag.Value{}
	fs.VisitAll(func(f *flag.Flag) {
		saved[f.Name] = f.Value
		f.Value = &recorder{Value: f.Value, name: f.Name, failed: &failed}
	})
	// The values are given back however Parse ends, a Set that panics
	// included.
	defer fs.VisitAll(func(f *flag.Flag) { f.Value = saved[f.Name] })
	err := fs.Parse(args)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, flag.ErrHelp):
		return flag.ErrHelp
	case failed != "":
		return fmt.Errorf("-%s: %w", failed, ErrValue)
	}
	msg := err.Error()
	// The flag package says this only of a flag fs defines, so name is
	// one of ours.
	if name, ok := strings.CutPrefix(msg, "flag needs an argument: -"); ok {
		return fmt.Errorf("-%s: %w", name, ErrNoValue)
	}
	if strings.HasPrefix(msg, "flag provided but not defined") {
		return ErrUnknown
	}
	return ErrSyntax
}

// recorder is a flag's value during Parse: it records the name of the
// first flag whose Set fails.
type recorder struct {
	flag.Value
	name   string
	failed *string
}

// Set sets the flag's value, and records the flag when it fails.
func (r *recorder) Set(s string) error {
	err := r.Value.Set(s)
	if err != nil && *r.failed == "" {
		*r.failed = r.name
	}
	return err
}

// IsBoolFlag keeps a boolean flag one that takes no value.
func (r *recorder) IsBoolFlag() bool {
	b, ok := r.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}
