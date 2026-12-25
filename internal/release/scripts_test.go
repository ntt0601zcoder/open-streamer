package release

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// scriptsDir is the directory of the release scripts, from the repository's root.
const scriptsDir = "scripts/release"

// noticesTest is the test of the checks that the bundle carries the licence notice of every library linked into its
// FFmpeg (scripts/ffmpeg-notices.sh) and has the encoders that the list of those libraries names
// (scripts/ostranscoder-probes.sh), from the repository's root.
const noticesTest = "scripts/ffmpeg-notices.test.sh"

// scriptTools are the programs the release scripts' tests run, besides sh and GNU tar.
var scriptTools = []string{"bash", "git", "sha256sum", "zip", "unzip", "jq"}

// TestReleaseScripts runs each scripts/release/*.test.sh, and scripts/ffmpeg-notices.test.sh, with sh, with the
// repository root (../..) as the working directory, as a subtest named after the file, and fails with the script's
// output when it exits non-zero. shared.test.sh is one of them. It is skipped on Windows. It needs bash, git,
// sha256sum, GNU tar, zip, unzip and jq on PATH: a missing one skips the test with its name, or fails it when
// OS_REQUIRE_PEERS=1 (CI sets it).
func TestReleaseScripts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the release scripts are POSIX sh, run by the release workflow on Linux")
	}
	for _, tool := range scriptTools {
		testpeer.Require(t, tool)
	}
	requireGNUTar(t)

	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("the repository root: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(scriptsDir), "*.test.sh"))
	if err != nil {
		t.Fatalf("list %s/*.test.sh: %v", scriptsDir, err)
	}
	scripts := make([]string, 0, len(files)+1)
	for _, f := range files {
		scripts = append(scripts, scriptsDir+"/"+filepath.Base(f))
	}
	// The drift check of the files shared with the console must never drop out of the run.
	if !slices.Contains(scripts, scriptsDir+"/shared.test.sh") {
		t.Fatalf("%s/shared.test.sh is missing; found %v", scriptsDir, scripts)
	}
	scripts = append(scripts, noticesTest)

	for _, script := range scripts {
		t.Run(path.Base(script), func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "sh", script)
			cmd.Dir = root
			// A process the script leaves holding its output must not hang the test.
			cmd.WaitDelay = 30 * time.Second
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("sh %s: %v\n%s", script, err, pathless(string(out), root))
			}
		})
	}
}

// requireGNUTar skips the test, or fails it when OS_REQUIRE_PEERS=1, unless tar on PATH is GNU tar: the
// release archives use its --sort, --mtime, --owner and --group.
func requireGNUTar(t *testing.T) {
	t.Helper()
	tar := testpeer.Require(t, "tar")
	out, err := exec.CommandContext(t.Context(), tar, "--version").Output()
	if err == nil && strings.Contains(string(out), "GNU tar") {
		return
	}
	if os.Getenv(testpeer.EnvRequire) == "1" {
		t.Fatal("peer tar is not GNU tar")
	}
	t.Skip("peer tar is not GNU tar")
}

// pathless replaces the repository root and the temporary directory in a script's output, so that a failure
// names no host path.
func pathless(out, root string) string {
	out = strings.ReplaceAll(out, root, "<repo>")
	if tmp := os.TempDir(); tmp != "" && tmp != "/" {
		out = strings.ReplaceAll(out, tmp, "<tmp>")
	}
	return out
}
