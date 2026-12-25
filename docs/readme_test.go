package docs_test

// README's quick start (R-DC9): five commands that build the server, make
// its config and start it. The test runs the step that makes the config the
// way the shell would leave it, and opens the result with config.Open, which
// refuses a file with any group or other bit: a quick start whose config the
// server refuses fails here, not on a reader's machine.

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
)

// readmeQuickStart is the number of commands of README's quick start
// (R-DC9's five lines).
const readmeQuickStart = 5

// readmeConfig is the config file the quick start makes and starts with.
const readmeConfig = "openstreamer.yaml"

// readmeQuickStartCommands returns the commands of the first sh block under
// README's "## Quick start", each without its trailing comment.
func readmeQuickStartCommands(t *testing.T, text string) []string {
	t.Helper()
	_, section, ok := strings.Cut(text, "\n## Quick start\n")
	if !ok {
		t.Fatal(`README has no "## Quick start"`)
	}
	section, _, _ = strings.Cut(section, "\n## ")
	_, block, ok := strings.Cut(section, "\n```sh\n")
	if !ok {
		t.Fatal(`README's "Quick start" has no sh block`)
	}
	block, _, ok = strings.Cut(block, "\n```")
	if !ok {
		t.Fatal(`README's "Quick start" sh block is not closed`)
	}
	var out []string
	for line := range strings.SplitSeq(block, "\n") {
		cmd, _, _ := strings.Cut(line, "#")
		if cmd = strings.TrimSpace(cmd); cmd != "" {
			out = append(out, cmd)
		}
	}
	return out
}

// readmeConfigMode returns the mode the command cmd leaves the config file
// with, and its source, when cmd copies a file to it: "install -m MODE SRC
// DST" sets MODE; cp leaves the umask's mode, 0644 under the usual umask.
func readmeConfigMode(t *testing.T, cmd string) (os.FileMode, string, bool) {
	t.Helper()
	f := strings.Fields(cmd)
	if len(f) < 3 || f[len(f)-1] != readmeConfig {
		return 0, "", false
	}
	switch f[0] {
	case "cp":
		if len(f) != 3 {
			t.Fatalf("README's quick start: %q: want cp SRC %s", cmd, readmeConfig)
		}
		return 0o644, f[1], true
	case "install":
		if len(f) != 5 || f[1] != "-m" {
			t.Fatalf("README's quick start: %q: want install -m MODE SRC %s", cmd, readmeConfig)
		}
		m, err := strconv.ParseUint(f[2], 8, 32)
		if err != nil {
			t.Fatalf("README's quick start: %q: the mode is not octal", cmd)
		}
		return os.FileMode(m), f[3], true
	default:
		return 0, "", false
	}
}

// readmeRelative is err's text with the repository's root left out, so
// that no test output names a host path.
func readmeRelative(root string, err error) string {
	return strings.ReplaceAll(err.Error(), root+string(filepath.Separator), "")
}

// TestReadmeQuickStart: README's quick start has five commands; it builds
// the server, makes the config from the committed example with a mode the
// server accepts, and starts the server on that config.
func TestReadmeQuickStart(t *testing.T) {
	root := repoRoot(t)
	text, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("README.md: %s", readmeRelative(root, err))
	}
	cmds := readmeQuickStartCommands(t, string(text))
	if len(cmds) != readmeQuickStart {
		t.Fatalf("README's quick start has %d commands, want %d: %q", len(cmds), readmeQuickStart, cmds)
	}
	if cmds[0] != "make build" {
		t.Errorf("README's quick start opens with %q, want make build", cmds[0])
	}
	if want := "bin/openstreamer -config " + readmeConfig; cmds[len(cmds)-1] != want {
		t.Errorf("README's quick start ends with %q, want %q", cmds[len(cmds)-1], want)
	}
	var made int
	for _, cmd := range cmds {
		mode, src, ok := readmeConfigMode(t, cmd)
		if !ok {
			continue
		}
		made++
		example, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(src)))
		if err != nil {
			t.Errorf("README's quick start: %q: %s", cmd, readmeRelative(root, err))
			continue
		}
		if runtime.GOOS == "windows" {
			continue // config.Open checks the mode on Unix only
		}
		dst := filepath.Join(t.TempDir(), readmeConfig)
		if err := os.WriteFile(dst, example, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dst, mode); err != nil {
			t.Fatal(err)
		}
		if _, _, err := config.Open(dst); err != nil {
			// config.Open's error names the file: the test names it as
			// README does, never by its temporary path.
			t.Errorf("README's quick start: %q leaves mode %04o, and the server refuses it: %s",
				cmd, mode, strings.ReplaceAll(err.Error(), dst, readmeConfig))
		}
	}
	if made != 1 {
		t.Errorf("README's quick start makes %s %d times, want once", readmeConfig, made)
	}
}
