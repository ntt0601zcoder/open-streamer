package docs_test

// The install page's section on a release archive, held to the script that
// packs the archive: a new entry of a Linux archive fails here until the
// page names it and its commands install it.

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// installHeading is the section of install.md that installs an archive.
const installHeading = "Install a release archive"

// installExample is the one entry that the page names and leaves in the
// unpacked directory: the operator writes a config of their own.
const installExample = "openstreamer.example.yaml"

// installStageRE is a platform's stage in build.sh, and the path below it.
var installStageRE = regexp.MustCompile(`"\$stage/\$name(/[^"]*)?"`)

// installNameRE is an entry's name, which archives.sh allows.
var installNameRE = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)

// installStageEntries lists the top-level entries that the text of build.sh
// puts in a Linux platform's stage, sorted. Every command that names the
// stage must have a form read here, so that no entry is missed: a path
// below the stage gives its first element, and a cp into the stage itself
// gives the last element of each source.
func installStageEntries(script string) (entries, problems []string) {
	add := func(name, line string) {
		if !installNameRE.MatchString(name) {
			problems = append(problems, fmt.Sprintf("the entry %q is not a plain name: %s", name, line))
			return
		}
		entries = append(entries, name)
	}
	script = strings.ReplaceAll(script, "\\\n", " ")
	for line := range strings.SplitSeq(script, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if strings.HasPrefix(line, "#") || !strings.Contains(line, "$stage/$name") {
			continue
		}
		found := installStageRE.FindAllStringSubmatch(line, -1)
		if len(found) != strings.Count(line, "$stage/$name") {
			problems = append(problems, "the stage is not one quoted word: "+line)
			continue
		}
		for _, m := range found {
			if below := strings.TrimPrefix(m[1], "/"); below != "" {
				// $exe is empty on Linux, and a .exe is a Windows program.
				first, _, _ := strings.Cut(strings.TrimSuffix(below, "$exe"), "/")
				if !strings.HasSuffix(first, ".exe") {
					add(first, line)
				}
				continue
			}
			f := strings.Fields(line)
			switch {
			case f[0] == "mkdir":
			case f[0] == "cp" && strings.HasSuffix(line, m[0]):
				for _, src := range f[1 : len(f)-1] {
					if !strings.HasPrefix(src, "-") {
						add(path.Base(strings.Trim(src, `"`)), line)
					}
				}
			default:
				problems = append(problems, "this command fills the stage in a form the test cannot read: "+line)
			}
		}
	}
	slices.Sort(entries)
	return slices.Compact(entries), problems
}

// installSection returns the part of p from its "## name" heading to the
// next heading of that level.
func installSection(t *testing.T, p page, name string) page {
	t.Helper()
	start, end := -1, len(p.lines)
	for _, h := range headings(p) {
		i := h.line - p.first
		switch {
		case h.level == 2 && h.text == name:
			start = i
		case h.level <= 2 && start >= 0 && i < end:
			end = i
		}
	}
	if start < 0 {
		t.Fatalf("%s has no heading %q", p.path, "## "+name)
	}
	return page{path: p.path, lines: p.lines[start:end], first: p.lineNo(start)}
}

// installPrograms are the entries that an install command may put in place.
// Any other entry may be a directory, which only a recursive cp installs.
var installPrograms = []string{"openstreamer", "ostranscoder"}

// installOperands lists the operands of p's sh blocks, the last one, the
// destination, left out: those of the install commands, and those of the
// recursive cp commands.
func installOperands(p page) (files, trees []string) {
	for _, f := range fences(p) {
		if f.info != "sh" {
			continue
		}
		for line := range strings.SplitSeq(f.body, "\n") {
			w := strings.Fields(strings.TrimPrefix(line, "sudo "))
			switch {
			case len(w) < 3:
			case w[0] == "install":
				files = append(files, w[1:len(w)-1]...)
			case w[0] == "cp" && w[1] == "-R":
				trees = append(trees, w[2:len(w)-1]...)
			}
		}
	}
	return files, trees
}

// TestInstallArchiveMatchesRelease holds the section to the release: the
// addresses of the archive and of SHA256SUMS, the check of the digest, and
// every entry that scripts/release/build.sh puts in a Linux archive.
func TestInstallArchiveMatchesRelease(t *testing.T) {
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "scripts", "release", "build.sh"))
	if err != nil {
		t.Fatal(err)
	}
	entries, problems := installStageEntries(string(script))
	for _, pr := range problems {
		t.Errorf("build.sh: %s", pr)
	}
	for _, name := range []string{"openstreamer", "ostranscoder", "lib", installExample} {
		if !slices.Contains(entries, name) {
			t.Errorf("build.sh: %s is not read as an entry of a Linux archive (read: %q)", name, entries)
		}
	}

	s := installSection(t, pageAt(t, "getting-started/install.md"), installHeading)
	text := strings.Join(s.lines, "\n")
	const from = "curl -fsSLO https://github.com/ntt0601zcoder/open-streamer/releases/download/<version>/"
	for _, want := range []string{
		from + "open-streamer-<version>-linux-<arch>.tar.gz\n",
		from + "SHA256SUMS\n",
		"sha256sum -c --ignore-missing SHA256SUMS",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%s: the section %q does not hold %q", s.path, installHeading, want)
		}
	}

	var named []string
	_, in := scanFences(s)
	for i, l := range s.lines {
		if in[i] == outside {
			named = append(named, spans(l)...)
		}
	}
	files, trees := installOperands(s)
	for _, e := range entries {
		if !slices.Contains(named, e) {
			t.Errorf("%s: the section %q does not name the archive's entry `%s`", s.path, installHeading, e)
		}
		if e == installExample || slices.Contains(installPrograms, e) && slices.Contains(files, e) {
			continue
		}
		if !slices.ContainsFunc(trees, func(o string) bool {
			ok, err := path.Match(o, e)
			return err == nil && ok
		}) {
			t.Errorf("%s: no command of the section %q installs %s (a program needs install or cp -R, any other entry cp -R)", s.path, installHeading, e)
		}
	}
}

// TestInstallStageEntries runs the reading of build.sh on small scripts: the
// forms it knows, and the ones it must report rather than skip.
func TestInstallStageEntries(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		want         []string
		problems     int
	}{
		{"mkdir", `mkdir -p -- "$stage/$name"`, nil, 0},
		{"comment", `# "$stage/$name/x" is a stage`, nil, 0},
		{"output", "set -- build \\\n\t-o \"$stage/$name/openstreamer$exe\" ./cmd/openstreamer", []string{"openstreamer"}, 0},
		{"one file", `cp -- LICENSE "$stage/$name/LICENSE"`, []string{"LICENSE"}, 0},
		{"below a directory", `cp -- a "$stage/$name/LICENSE-x/a"`, []string{"LICENSE-x"}, 0},
		{"many", "cp -R -- \"$d/lib\" \"$d/a\" \\\n\t\"$stage/$name/\"", []string{"a", "lib"}, 0},
		{"redirection", `sh notices.sh >"$stage/$name/NOTICE"`, []string{"NOTICE"}, 0},
		{"a windows program", `set -- "$stage/$name/openstreamer.exe"`, nil, 0},
		{"another argument", `set -- "$@" "$stage/$name/ostranscoder"`, []string{"ostranscoder"}, 0},
		{"notices", `if ! go run ./cmd/osci notices "$stage/$name/LICENSE-go" "$@" </dev/null >/dev/null 2>&1 ||` + "\n" +
			`[ ! -s "$stage/$name/LICENSE-go/go/LICENSE" ]; then`, []string{"LICENSE-go"}, 0},
		{"a directory of a variable", `mkdir -p -- "$stage/$name/LICENSE-console/$(dirname -- "$f")"`, []string{"LICENSE-console"}, 0},
		{"a file of a variable", `cp -- "$site/$f" "$stage/$name/LICENSE-console/$f"`, []string{"LICENSE-console"}, 0},
		{"another command", `tar -C "$stage/$name" -xf x.tar`, nil, 1},
		{"a variable", `cp -- "$f" "$stage/$name/"`, nil, 1},
		{"a variable below", `cp -- x "$stage/$name/$f"`, nil, 1},
		{"not quoted", `cp -- x $stage/$name/x`, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, problems := installStageEntries(tc.script)
			if !slices.Equal(got, tc.want) || len(problems) != tc.problems {
				t.Errorf("entries %q, problems %q; want %q and %d problems", got, problems, tc.want, tc.problems)
			}
		})
	}
}
