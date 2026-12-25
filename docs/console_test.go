package docs_test

// The console's pages and the console the server embeds: the pull request
// that pins a new release (contribute/release.md, step 3) also brings the
// pages that describe it.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/console"
)

// consolePages are the places, relative to docs/, that name the version of
// the embedded console, each with an expression for it that must match at
// least once. concepts/console.md's "such as v2.0.0" is an example of the
// lock's form and none of them.
var consolePages = []struct {
	path string
	re   *regexp.Regexp
}{
	{"how-to/use-the-console.md", regexp.MustCompile(`"mode":"embedded","version":"([^"]*)"`)},
	{"concepts/console.md", regexp.MustCompile(`This server embeds console \[([^\]]*)\]`)},
	{"concepts/console.md", regexp.MustCompile(`open-streamer-console/releases/tag/([^)\s]*)`)},
}

// consoleProblems says which of texts, the pages by path, do not name the
// console release version.
func consoleProblems(version string, texts map[string]string) []string {
	var out []string
	for _, c := range consolePages {
		found := c.re.FindAllStringSubmatch(texts[c.path], -1)
		if len(found) == 0 {
			out = append(out, c.path+": nothing matches "+c.re.String())
		}
		for _, m := range found {
			if m[1] != version {
				out = append(out, c.path+": names console "+m[1]+", and console.lock pins "+version)
			}
		}
	}
	return out
}

// TestConsolePagesMatchLock holds the pages about the console to the
// release that console.lock pins, so that a new pin fails until somebody
// has gone through them.
func TestConsolePagesMatchLock(t *testing.T) {
	lock, err := console.ReadLock()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(lock.Version, "v") {
		t.Skipf("the lock is of a local build, %s, which is never committed", lock.Version)
	}
	texts := map[string]string{}
	for _, c := range consolePages {
		b, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", filepath.FromSlash(c.path)))
		if err != nil {
			t.Fatal(err)
		}
		texts[c.path] = string(b)
	}
	for _, p := range consoleProblems(lock.Version, texts) {
		t.Errorf("%s: describe the pinned console in the pages that docs/contribute/release.md, step 3, lists, its table of pages included", p)
	}

	// Another pin, or a page that lost its version, is a problem.
	if got := consoleProblems(lock.Version+"9", texts); len(got) < len(consolePages) {
		t.Errorf("another version: %d problems, want at least %d: %q", len(got), len(consolePages), got)
	}
	if got := consoleProblems(lock.Version, nil); len(got) != len(consolePages) {
		t.Errorf("no pages: %q", got)
	}
}
