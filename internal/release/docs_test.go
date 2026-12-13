package release

import (
	"bufio"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The maintainer's docs against the release scripts and workflows (the plan's R-RL15, Task 11): every message
// README "Releasing" quotes is one a script prints, word for word, so a changed message fails here until the
// README follows it. The texts are read whitespace-collapsed, as Markdown renders them.

const (
	readmePath      = "../../README.md"
	claudePath      = "../../CLAUDE.md"
	makefilePath    = "../../Makefile"
	rebuildPlanPath = "../../docs/REBUILD_PLAN.md"
	sharedSumsPath  = "../../scripts/release/shared.sha256"
	scriptPath      = "../../scripts/release/"
)

// docMessages are the messages README "Releasing" quotes, as each script writes them (shell variables included);
// the README writes the same text with vX.Y.Z for the version, vA.B.C for another version and nnn for the status.
var docMessages = []struct{ script, msg string }{
	{"publish.sh", `GitHub refused the release (HTTP $status): nothing is published`},
	{"publish.sh", `$tag is tagged at this commit but has no release: it was withdrawn or tagged by hand; release the next PATCH`},
	{"publish.sh", `release has moved on from this commit: nothing is published`},
	{"publish.sh", `a draft of $tag could not be deleted: nothing is published`},
	{"publish.sh", `$tag is already public: nothing to do`},
	{"publish.sh", `$tag was tagged when the run began and is not now: re-run all jobs`},
	{"plan.sh", `the version is not vMAJOR.MINOR.PATCH`},
	{"plan.sh", `$v is already tagged at this commit: nothing to do`},
	{"plan.sh", `the head of release is not a merge commit of main: merge the pull request with "Create a merge commit"`},
	{"plan.sh", `the pull request's source is not this repository's main`},
	{"plan.sh", `the merged branch is not main`},
	{"plan.sh", `release holds content that main does not`},
	{"plan.sh", `$v is already tagged: bump the version on main`},
	{"plan.sh", `$v is not above $top, the highest version tagged`},
	{"repo.sh", `console.lock does not pin a release`},
	{"repo.sh", `console.lock pins $_rc, which does not share MAJOR.MINOR with $1`},
	{"promoted.sh", `$tag has no release`},
	{"promoted.sh", `$tag is not promoted: it is still a pre-release or a draft`},
	{"promoted.sh", `$tag is promoted but Latest is $latest: edit the release, tick \"Set as the latest release\", then run this again`},
	{"notes.sh", `sha256sum -c --ignore-missing SHA256SUMS`},
}

var (
	archivesRE = regexp.MustCompile(`(\d+) archives`)
	spaceRE    = regexp.MustCompile(`\s+`)
	versionVR  = regexp.MustCompile(`\$(tag|v|1)\b`)
	otherVR    = regexp.MustCompile(`\$(top|_rc|latest)\b`)
)

// flat is text with every run of white space made one space.
func flat(text string) string { return spaceRE.ReplaceAllString(text, " ") }

// asDoc is a script's message as the README writes it.
func asDoc(msg string) string {
	msg = strings.ReplaceAll(msg, `\"`, `"`)
	msg = strings.ReplaceAll(msg, "$status", "nnn")
	msg = otherVR.ReplaceAllString(msg, "vA.B.C")
	return versionVR.ReplaceAllString(msg, "vX.Y.Z")
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", strings.TrimPrefix(path, "../../"), err)
	}
	return string(b)
}

// mdBlock is text from the line heading to the next heading of its level or above (outside code fences), or
// fails the test when text has no such line.
func mdBlock(t *testing.T, text, heading string) (block, next string) {
	t.Helper()
	level := strings.IndexByte(heading, ' ')
	var out []string
	in, fenced := false, false
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(line, "#") {
			n := len(line) - len(strings.TrimLeft(line, "#"))
			if in && n <= level && strings.HasPrefix(line[n:], " ") {
				return strings.Join(out, "\n"), line
			}
			if line == heading {
				in = true
				continue
			}
		}
		if in {
			out = append(out, line)
		}
	}
	if !in {
		t.Fatalf("no heading %q", heading)
	}
	return strings.Join(out, "\n"), ""
}

func releasing(t *testing.T) string {
	t.Helper()
	block, _ := mdBlock(t, readText(t, readmePath), "### Releasing")
	return block
}

// TestReleasingPlace: README has "### Releasing" just before "### Metrics and logs" (R-RL15).
func TestReleasingPlace(t *testing.T) {
	_, next := mdBlock(t, readText(t, readmePath), "### Releasing")
	if next != "### Metrics and logs" {
		t.Errorf("the heading after Releasing is %q, want %q", next, "### Metrics and logs")
	}
}

// TestReleasingQuotesScripts: each message of docMessages is a whole string of its script (between quotes, or a
// line of a here-document), and README "Releasing" quotes it whole, between backquotes, with or without
// "release: ".
func TestReleasingQuotesScripts(t *testing.T) {
	text := flat(releasing(t))
	for _, m := range docMessages {
		t.Run(m.script+": "+m.msg, func(t *testing.T) {
			if !wholeIn(readText(t, scriptPath+m.script), m.msg) {
				t.Fatalf("scripts/release/%s does not print %q", m.script, m.msg)
			}
			doc := asDoc(m.msg)
			if !strings.Contains(text, "`"+doc+"`") && !strings.Contains(text, "`release: "+doc+"`") {
				t.Errorf("README \"Releasing\" does not quote %q", doc)
			}
		})
	}
}

// wholeIn reports whether script holds msg as a whole string: after a quote or a line's indentation, and before
// a quote or the end of a line.
func wholeIn(script, msg string) bool {
	for i := 0; ; {
		j := strings.Index(script[i:], msg)
		if j < 0 {
			return false
		}
		at, end := i+j, i+j+len(msg)
		line := script[strings.LastIndexByte(script[:at], '\n')+1 : at]
		opened := strings.TrimLeft(line, " \t") == "" || strings.ContainsRune("\"'", rune(script[at-1]))
		if at > 0 && opened && end < len(script) && strings.ContainsRune("\"'\n", rune(script[end])) {
			return true
		}
		i = at + 1
	}
}

var (
	fenceRE      = regexp.MustCompile("(?s)```.*?```")
	backquotedRE = regexp.MustCompile("`([^`]+)`")
)

// commandPrefixes start the backquoted commands of README "Releasing", which are not messages.
var commandPrefixes = []string{"gh ", "git ", "go ", "make ", "openstreamer ", "plan.sh ", "sha256sum "}

// TestReleasingQuotesKnown: every backquoted span of README "Releasing" of three words or more that is not a
// command is a known message (with or without "release: ") or a fragment of one, and a span with ": " is a whole
// message, so a shortened or altered copy of a message fails too; "…" stands for any text, and `release: …` for
// any line.
func TestReleasingQuotesKnown(t *testing.T) {
	known := make([]string, 0, len(docMessages))
	for _, m := range docMessages {
		known = append(known, asDoc(m.msg))
	}
	spans := backquotedRE.FindAllStringSubmatch(fenceRE.ReplaceAllString(flat(releasing(t)), ""), -1)
	checked := 0
	for _, sp := range spans {
		q := strings.TrimPrefix(sp[1], "release: ")
		if q == "…" || len(strings.Fields(q)) < 3 || slices.ContainsFunc(commandPrefixes, func(p string) bool {
			return strings.HasPrefix(q, p)
		}) {
			continue
		}
		checked++
		whole := strings.Contains(q, ": ") || strings.HasPrefix(sp[1], "release: ")
		if !slices.ContainsFunc(known, func(m string) bool { return quotes(m, q, whole) }) {
			t.Errorf("README \"Releasing\" quotes %q, which is not a whole message of a script or a fragment of one", sp[0])
		}
	}
	if checked == 0 {
		t.Fatalf("README \"Releasing\" quotes no message")
	}
}

// quotes reports whether q, where "…" stands for any text, is msg (whole) or a part of it (not whole).
func quotes(msg, q string, whole bool) bool {
	parts := strings.Split(q, "…")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	re := strings.Join(parts, ".+")
	if whole {
		re = "^" + re + "$"
	}
	return regexp.MustCompile(re).MatchString(msg)
}

// TestReleasingSteps: the steps the user follows, in order.
func TestReleasingSteps(t *testing.T) {
	text := flat(releasing(t))
	steps := []string{
		"1. In a pull request into `main`, edit the file `VERSION`",
		"make console-sync VERSION=vA.B.C SHA256=",
		"2. Open a pull request from `main` into `release`, titled `Release vX.Y.Z`",
		`3. Merge it with "Create a merge commit"`,
		"4. About 45 to 70 minutes later",
		"as a pre-release with",
		`5. Try it with the console it embeds.`,
		"promote the console first if its release is still a pre-release, then the server",
		`clear "Set as a pre-release", tick "Set as the latest release"`,
		"6. A bad candidate: Delete the release",
	}
	last := -1
	for _, s := range steps {
		i := strings.Index(text, s)
		if i < 0 {
			t.Errorf("README \"Releasing\" lacks %q", s)
			continue
		}
		if i < last {
			t.Errorf("%q comes before the step above it", s)
		}
		last = i
	}
}

// TestReleasingNever: what never to do.
func TestReleasingNever(t *testing.T) {
	text := flat(releasing(t))
	for _, s := range []string{
		"Never push a `v*` tag by hand.",
		"`git tag -l 'v*'` against `git ls-remote --tags origin`",
		`Never click "Update branch"`,
		"Do not draft a release by hand",
		"Never pass `--cleanup-tag`",
		"`[skip ci]`",
		"Do not re-run an old release run while another is queued",
		"By policy no job edits, promotes or deletes a published release",
		"`publish` deletes only the drafts of its own tag",
	} {
		if !strings.Contains(text, s) {
			t.Errorf("README \"Releasing\" lacks %q", s)
		}
	}
}

// TestReleasingNamesJobs: every job of the three release workflows is named in backquotes, and the Actions
// paths name the workflows as their files do.
func TestReleasingNamesJobs(t *testing.T) {
	text := flat(releasing(t))
	for _, f := range releaseFiles {
		w := loadWorkflow(t, f)
		for name := range w.jobs(t) {
			if !strings.Contains(text, "`"+name+"`") {
				t.Errorf("README \"Releasing\" does not name %s's job %s", f, name)
			}
		}
	}
	for f, path := range map[string]string{
		"release.yml":  "Actions → %s → Run workflow",
		"promoted.yml": "Actions → %s → Run workflow",
	} {
		name, _ := loadWorkflow(t, f).doc["name"].(string)
		if name == "" {
			t.Fatalf("%s has no name", f)
		}
		if s := fmt.Sprintf(path, name); !strings.Contains(text, s) {
			t.Errorf("README \"Releasing\" lacks %q", s)
		}
	}
	for f, pair := range map[string][2]string{
		"release-gate.yml": {"sh scripts/release/plan.sh --pr", "`release-gate` (`plan.sh --pr`)"},
		"release.yml":      {"workflow_dispatch:", "(`gh workflow run release.yml --ref rebuild`)"},
	} {
		if !strings.Contains(readText(t, workflowsDir+"/"+f), pair[0]) || !strings.Contains(text, pair[1]) {
			t.Errorf("%s lacks %q or README \"Releasing\" lacks %q", f, pair[0], pair[1])
		}
	}
	if !strings.Contains(text, "a rehearsal: it publishes nothing") {
		t.Errorf("README \"Releasing\" does not say the rehearsal publishes nothing")
	}
}

// TestReleasingTables: "When something goes wrong" has R-RL11's eighteen rows, and the archive table counts
// the platforms of platforms.txt.
func TestReleasingTables(t *testing.T) {
	block, _ := mdBlock(t, readText(t, readmePath), "#### When something goes wrong")
	rows := 0
	for line := range strings.Lines(block) {
		if strings.HasPrefix(line, "|") {
			rows++
		}
	}
	if rows-2 != 18 { // the header and its rule
		t.Errorf("When something goes wrong has %d rows, want 18", rows-2)
	}
	text := flat(releasing(t))
	n := len(readPlatforms(t))
	counts := archivesRE.FindAllStringSubmatch(text, -1)
	if len(counts) == 0 {
		t.Errorf("README \"Releasing\" does not count the archives")
	}
	for _, c := range counts {
		if c[1] != strconv.Itoa(n) {
			t.Errorf("README \"Releasing\" says %q; platforms.txt has %d platforms", c[0], n)
		}
	}
	for _, s := range []string{
		fmt.Sprintf("%d archives and `SHA256SUMS`", n),
		"`open-streamer-vX.Y.Z-<platform>.tar.gz`",
		"glibc 2.39 or later",
	} {
		if !strings.Contains(text, s) {
			t.Errorf("README \"Releasing\" lacks %q", s)
		}
	}
}

// TestReleasingWhen: the flow starts once PR #53 merges v2 into main, after M6r and M6c and before M7 (the
// user's decision Q2 of 2026-12-13).
func TestReleasingWhen(t *testing.T) {
	text := flat(releasing(t))
	if !strings.Contains(text, "This is how the server is released once v2 is merged into `main` (PR #53, after M6r and M6c).") {
		t.Errorf("README \"Releasing\" does not say the flow starts once PR #53 merges v2 into main")
	}
	if strings.Contains(text, "M7") {
		t.Errorf("README \"Releasing\" still ties the flow to M7")
	}
}

// TestReleasingNoReleaseMayBeDraft: promoted.sh's "has no release" also answers a release that is still a draft,
// since the workflow's read-only token sees no drafts (trial facts, T7); the README says so where it quotes it.
func TestReleasingNoReleaseMayBeDraft(t *testing.T) {
	text := flat(releasing(t))
	const want = "Given a tag that has no release, or whose release is still a draft (the workflow's token is read-only and sees no drafts), it fails with `release: vX.Y.Z has no release`."
	if !strings.Contains(text, want) {
		t.Errorf("README \"Releasing\" lacks %q", want)
	}
}

// TestReleasingDevBuildsAndSharedFiles: the development stamp as the Makefile writes it, and the shared files
// as shared.sha256 lists them.
func TestReleasingDevBuildsAndSharedFiles(t *testing.T) {
	text := flat(releasing(t))
	mk := readText(t, makefilePath)
	for _, pair := range [][2]string{
		{"`vX.Y.Z-dev+<commit>`", "-X main.version=$$v-dev+$$c"},
		{"`vX.Y.Z-dev+unknown`", "\tc=unknown; \\\n"},
	} {
		if !strings.Contains(text, pair[0]) || !strings.Contains(mk, pair[1]) {
			t.Errorf("README %q or Makefile %q is missing", pair[0], pair[1])
		}
	}
	sums := strings.Fields(readText(t, sharedSumsPath))
	if len(sums) == 0 || len(sums)%2 != 0 {
		t.Fatalf("shared.sha256 is not sha256sum lines")
	}
	for i := 1; i < len(sums); i += 2 {
		if !strings.Contains(text, "`"+sums[i]+"`") {
			t.Errorf("README \"Releasing\" does not name the shared file %s", sums[i])
		}
	}
	if !strings.Contains(text, "byte for byte") {
		t.Errorf("README \"Releasing\" does not say the shared files are the console's byte for byte")
	}
}

// TestReadmeNoReleaseCandidates: -rc appears once in README, to say there is none (D2).
func TestReadmeNoReleaseCandidates(t *testing.T) {
	readme := flat(readText(t, readmePath))
	if n := strings.Count(readme, "-rc"); n != 1 {
		t.Errorf("README names -rc %d times, want 1", n)
	}
	if !strings.Contains(flat(releasing(t)), "There are no release candidates (no `-rc.N`)") {
		t.Errorf("README \"Releasing\" does not say there are no release candidates")
	}
}

// TestClaudeReleases: CLAUDE.md's commands and its "Releases" paragraph (Task 11 Step 2).
func TestClaudeReleases(t *testing.T) {
	claude := readText(t, claudePath)
	if !strings.Contains(claude, "\nmake test-release ") {
		t.Errorf("CLAUDE.md's commands lack make test-release")
	}
	if !strings.Contains(readText(t, makefilePath), "\ntest-release:") {
		t.Errorf("the Makefile has no test-release target")
	}
	var para string
	for p := range strings.SplitSeq(claude, "\n\n") {
		if strings.HasPrefix(p, "**Releases.**") {
			para = flat(p)
		}
	}
	if para == "" {
		t.Fatalf("CLAUDE.md has no paragraph **Releases.**")
	}
	for _, s := range []string{
		"`VERSION`", "merge of `main` into `release`", "`scripts/release/plan.sh`", "`publish.sh`",
		"`shared.test.sh`", "Never push a `v*` tag by hand", "no workflow job edits or promotes a release",
		"`publish` creates, and deletes only the drafts of its own tag first",
	} {
		if !strings.Contains(para, s) {
			t.Errorf("CLAUDE.md's Releases paragraph lacks %q", s)
		}
	}
	for name := range loadWorkflow(t, "release.yml").jobs(t) {
		if !strings.Contains(para, "`"+name+"`") {
			t.Errorf("CLAUDE.md's Releases paragraph does not name release.yml's job %s", name)
		}
	}
}

// TestRebuildPlanM6r: the milestone table has M6r after M6b; the server's first release follows PR #53's merge
// into main, after M6r and M6c and before M7, and M7 soaks that pre-release before Task 18 promotes it (the
// user's decision Q2 of 2026-12-13).
func TestRebuildPlanM6r(t *testing.T) {
	plan := readText(t, rebuildPlanPath)
	m6b := strings.Index(plan, "\n| M6b (")
	m6r := strings.Index(plan, "\n| M6r ([plan](superpowers/plans/2026-12-08-m6r-release-flow.md)")
	if m6b < 0 || m6r < 0 || m6r < m6b {
		t.Fatalf("REBUILD_PLAN.md's milestone table has no M6r row after M6b")
	}
	m7 := strings.Index(plan, "\n| M7 |")
	if m7 < 0 {
		t.Fatalf("REBUILD_PLAN.md has no M7 row")
	}
	row := func(at int) string { r, _, _ := strings.Cut(plan[at+1:], "\n"); return r }
	for _, c := range []struct{ where, text, want string }{
		{"the M6r row", row(m6r), "The server's own first release follows PR #53's merge of v2 into `main`, after M6r and M6c and before M7: Tasks 16 and 17 cut its `v2.0.0` pre-release, which M7 soaks, and Task 18 promotes it"},
		{"the M7 row", row(m7), "run the server's `v2.0.0` pre-release, cut by the release flow once PR #53 has merged v2 into `main` (M6r plan, Tasks 16 and 17), for 7 days with no S1 or S2 finding; then it is promoted (M6r plan, Task 18)"},
		{"REBUILD_PLAN.md", flat(plan), "- R-RL1: scope and the exit criterion, five points; the server's own release is cut once PR #53 has merged v2 into `main`, before M7 (Tasks 16 and 17), and promoted after M7's soak (Task 18)."},
	} {
		if !strings.Contains(c.text, c.want) {
			t.Errorf("%s lacks %q", c.where, c.want)
		}
	}
	if want := "v1 stays on `main` until PR #53 merges v2 into it, after M6r and M6c; M7 then soaks v2's first pre-release"; !strings.Contains(flat(plan), want) {
		t.Errorf("REBUILD_PLAN.md's decision lacks %q", want)
	}
	for _, old := range []string{
		"carried into M7", "so they run in M7", "then v2 is merged to `main`",
		"keeps running until v2 passes the cutover soak (M7); then v2 replaces it",
	} {
		if strings.Contains(flat(plan), old) {
			t.Errorf("REBUILD_PLAN.md still says %q, from before the user's decision Q2", old)
		}
	}
	if !strings.Contains(plan, "\nM6r, the release flow\n") {
		t.Errorf("REBUILD_PLAN.md has no section \"M6r, the release flow\"")
	}
}
