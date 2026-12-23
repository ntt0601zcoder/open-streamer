package scriptstest

// The root scripts of the soak, scripts/soak/*.sh, are POSIX sh, and so are
// their tests, which install into a temporary directory with shims for every
// program that would change the system. This file runs them with go test.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// scriptsDir is the directory of the soak's root scripts, from the
// repository's root.
const scriptsDir = "scripts/soak"

// TestSoakScripts runs each scripts/soak/*.test.sh with sh, as a subtest
// named after the file, and fails with the script's output when it exits
// non-zero. The files run in parallel. The scripts are for a Linux host with
// systemd: their tests need GNU find, and a du with -b.
func TestSoakScripts(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the soak's root scripts are for Linux with systemd")
	}
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("the repository root: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(scriptsDir), "*.test.sh"))
	if err != nil {
		t.Fatalf("list %s/*.test.sh: %v", scriptsDir, err)
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	// Each of the three scripts keeps its test.
	for _, want := range []string{"install.test.sh", "uninstall.test.sh", "upgrade.test.sh"} {
		if !slices.Contains(names, want) {
			t.Errorf("%s/%s is missing", scriptsDir, want)
		}
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), "sh", scriptsDir+"/"+name)
			cmd.Dir = root
			// A process the script leaves holding its output must not hang
			// the test.
			cmd.WaitDelay = 30 * time.Second
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("sh %s/%s: %v\n%s", scriptsDir, name, err, pathless(string(out), root))
			}
		})
	}
}

// pathless replaces the repository root and the temporary directory in a
// script's output, so that a failure names no host path.
func pathless(out, root string) string {
	out = strings.ReplaceAll(out, root, "<repo>")
	if tmp := os.TempDir(); tmp != "" && tmp != "/" {
		out = strings.ReplaceAll(out, tmp, "<tmp>")
	}
	return out
}
