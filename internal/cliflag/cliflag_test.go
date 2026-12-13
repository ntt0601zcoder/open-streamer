package cliflag

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newSet returns a FlagSet with one flag of each kind the tools use.
func newSet() (*flag.FlagSet, *string, *bool, *time.Duration) {
	fs := NewFlagSet("t")
	s := fs.String("root", "", "")
	b := fs.Bool("check", false, "")
	d := fs.Duration("ttl", 0, "")
	return fs, s, b, d
}

func TestParseValid(t *testing.T) {
	fs, s, b, d := newSet()
	require.NoError(t, Parse(fs, []string{"-root", "x", "-check", "-ttl=2s", "rest"}))
	assert.Equal(t, "x", *s)
	assert.True(t, *b)
	assert.Equal(t, 2*time.Second, *d)
	assert.Equal(t, []string{"rest"}, fs.Args())
	// The values are given back after the parse.
	_, wrapped := fs.Lookup("root").Value.(*recorder)
	assert.False(t, wrapped)
}

// No error quotes an argument: each holds a host path, and the only text
// besides the error's own is the name of a flag the set defines.
func TestParseQuotesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "in.ts")
	for name, tc := range map[string]struct {
		args []string
		want error
		text string
	}{
		"unknown flag":       {[]string{"-" + path}, ErrUnknown, "flag provided but not defined"},
		"unknown with value": {[]string{"--" + path + "=1"}, ErrUnknown, "flag provided but not defined"},
		"bad syntax":         {[]string{"-=" + path}, ErrSyntax, "bad flag syntax"},
		"bad duration":       {[]string{"-ttl", path}, ErrValue, "-ttl: invalid value"},
		"bad bool":           {[]string{"-check=" + path}, ErrValue, "-check: invalid value"},
		"no value":           {[]string{"-root"}, ErrNoValue, "-root: needs a value"},
	} {
		t.Run(name, func(t *testing.T) {
			fs, _, _, _ := newSet()
			var out bytes.Buffer
			fs.SetOutput(&out) // what the flag package would print
			err := Parse(fs, tc.args)
			require.ErrorIs(t, err, tc.want)
			assert.Equal(t, tc.text, err.Error())
			assert.NotContains(t, err.Error(), dir)
		})
	}
}

func TestParseHelp(t *testing.T) {
	fs, _, _, _ := newSet()
	assert.ErrorIs(t, Parse(fs, []string{"-h"}), flag.ErrHelp)
	fs, _, _, _ = newSet()
	assert.ErrorIs(t, Parse(fs, []string{"-help"}), flag.ErrHelp)
}

// A Value whose Set fails is named by its flag, and only the first one.
func TestParseCustomValue(t *testing.T) {
	fs := NewFlagSet("t")
	fs.Var(failing{}, "stream", "")
	fs.Var(failing{}, "rung", "")
	err := Parse(fs, []string{"-stream", "/x", "-rung", "/y"})
	require.ErrorIs(t, err, ErrValue)
	assert.Equal(t, "-stream: invalid value", err.Error())
}

// A Set that panics still leaves the flags' own values in place.
func TestParseRestoresOnPanic(t *testing.T) {
	fs := NewFlagSet("t")
	fs.Var(panicking{}, "stream", "")
	assert.Panics(t, func() { _ = Parse(fs, []string{"-stream", "x"}) })
	_, wrapped := fs.Lookup("stream").Value.(*recorder)
	assert.False(t, wrapped)
}

type panicking struct{}

func (panicking) String() string   { return "" }
func (panicking) Set(string) error { panic("set") }

type failing struct{}

func (failing) String() string   { return "" }
func (failing) Set(string) error { return errors.New("no /x") }

// NewFlagSet prints nothing, even for -h.
func TestNewFlagSetSilent(t *testing.T) {
	fs := NewFlagSet("t")
	assert.Equal(t, io.Discard, fs.Output())
	assert.ErrorIs(t, fs.Parse([]string{"-h"}), flag.ErrHelp)
	assert.Equal(t, flag.ContinueOnError, fs.ErrorHandling())
}
