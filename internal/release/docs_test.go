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
// the release procedure quotes is one a script prints, word for word, so a changed message fails here until the
// page follows it. The texts are read whitespace-collapsed, as Markdown renders them.
//
// The procedure was README's section "Releasing"; M6c's documentation site moved it to the page
// docs/contribute/release.md (M6c's R-DC7 and R-DC9), and README keeps one line linking it. The tests read the
// page, with the page's wording where it differs from README's, and check README's line.

const (
	readmePath      = "../../README.md"
	releasePagePath = "../../docs/contribute/release.md"
	releasePage     = "docs/contribute/release.md" // in the tests' messages
	claudePath      = "../../CLAUDE.md"
	makefilePath    = "../../Makefile"
	rebuildPlanPath = "../../docs/REBUILD_PLAN.md"
	sharedSumsPath  = "../../scripts/release/shared.sha256"
	scriptPath      = "../../scripts/release/"
)

// docMessages are the messages the release page quotes, as each script writes them (shell variables included);
// the page writes the same text with vX.Y.Z for the version, vA.B.C for another version and nnn for the status.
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
	{"repo.sh", `docs/releases/$1.md is missing: rename docs/releases/unreleased.md in the bump pull request`}, // F12, M6c's R-DC6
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

// ghMessages are GitHub's own messages that the release page quotes: no script prints them, and each is quoted
// whole.
var ghMessages = []string{
	`Multiple artifacts named "github-pages" were unexpectedly found`,
	`Tag "vX.Y.Z" is not allowed to deploy to github-pages due to environment protection rules.`,
}

// asDoc is a script's message as the page writes it.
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
func mdBlock(t *testing.T, text, heading string) string {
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
				return strings.Join(out, "\n")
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
	return strings.Join(out, "\n")
}

// releasing is the release procedure: the whole page.
func releasing(t *testing.T) string {
	t.Helper()
	return readText(t, releasePagePath)
}

// TestReleasingPlace: README's section "Releasing" (R-RL15) is one line, a link to the release page.
func TestReleasingPlace(t *testing.T) {
	block := mdBlock(t, readText(t, readmePath), "## Releasing")
	var lines []string
	for line := range strings.Lines(block) {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "](docs/contribute/release.md)") {
		t.Errorf("README \"Releasing\" is %q, want one line linking docs/contribute/release.md", lines)
	}
}

// TestReleasingQuotesScripts: each message of docMessages is a whole string of its script (between quotes, or a
// line of a here-document), and the release page quotes it whole, between backquotes, with or without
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
				t.Errorf("%s does not quote %q", releasePage, doc)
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

// commandPrefixes start the backquoted commands of the release page, which are not messages.
var commandPrefixes = []string{"gh ", "git ", "go ", "make ", "openstreamer ", "plan.sh ", "sha256sum "}

// TestReleasingQuotesKnown: every backquoted span of the release page of three words or more that is not a
// command is a known message (with or without "release: ") or a fragment of one, and a span with ": " is a whole
// message, so a shortened or altered copy of a message fails too; "…" stands for any text, and `release: …` for
// any line. GitHub's messages of ghMessages are known too, whole only.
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
		if !slices.ContainsFunc(known, func(m string) bool { return quotes(m, q, whole) }) && !slices.Contains(ghMessages, q) {
			t.Errorf("%s quotes %q, which is not a whole message of a script or a fragment of one", releasePage, sp[0])
		}
	}
	if checked == 0 {
		t.Fatalf("%s quotes no message", releasePage)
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
		"From a branch such as `bump-<version>`, open a pull request into `main` that does three things. 1. Edit the file `VERSION`",
		"make console-sync VERSION=vA.B.C SHA256=",
		"Open a pull request from `main` into `release`, titled `Release vX.Y.Z`",
		`Merge the pull request with "Create a merge commit"`,
		"About 45 to 70 minutes later",
		"as a pre-release, with",
		`Try the pre-release with the console that it embeds.`,
		"promote the console first if its release is still a pre-release, then the server",
		`Clear "Set as a pre-release", and tick "Set as the latest release"`,
		"### Build a candidate again A candidate that was never promoted can be built again under its own number",
		"### Withdraw a candidate 1. Delete the release",
	}
	last := -1
	for _, s := range steps {
		i := strings.Index(text, s)
		if i < 0 {
			t.Errorf("%s lacks %q", releasePage, s)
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
		"compare `git tag -l 'v*'` with `git ls-remote --tags origin`",
		`Never click "Update branch"`,
		"Do not draft a release by hand",
		"never pass `--cleanup-tag`",
		"`[skip ci]`",
		"Do not re-run an old release run while another one is queued",
		"By policy no job edits, promotes or deletes a published release",
		"`publish` deletes only the drafts of its own tag",
	} {
		if !strings.Contains(text, s) {
			t.Errorf("%s lacks %q", releasePage, s)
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
				t.Errorf("%s does not name %s's job %s", releasePage, f, name)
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
			t.Errorf("%s lacks %q", releasePage, s)
		}
	}
	for f, pair := range map[string][2]string{
		"release-gate.yml": {"sh scripts/release/plan.sh --pr", "`release-gate`, which is `plan.sh --pr`"},
		// F12 refuses a rehearsal of a version whose notes page is missing, so the page dispatches it on main
		// once the bump has merged, or on the bump's own branch before it merges.
		"release.yml": {"workflow_dispatch:", "gh workflow run release.yml --ref main"},
	} {
		if !strings.Contains(readText(t, workflowsDir+"/"+f), pair[0]) || !strings.Contains(text, pair[1]) {
			t.Errorf("%s lacks %q or %s lacks %q", f, pair[0], releasePage, pair[1])
		}
	}
	if !strings.Contains(text, "a rehearsal, which publishes nothing") {
		t.Errorf("%s does not say the rehearsal publishes nothing", releasePage)
	}
}

// TestReleasingTables: the page's table "Troubleshooting" (README's "When something goes wrong") has R-RL11's
// nineteen rows, and two more: the page splits row 18 (a marker in the merge commit's message, and one in the
// last commit message on main) and adds the row of the docs job; the archive table counts the platforms of
// platforms.txt.
func TestReleasingTables(t *testing.T) {
	block := mdBlock(t, releasing(t), "## Troubleshooting")
	rows := 0
	for line := range strings.Lines(block) {
		if strings.HasPrefix(line, "|") {
			rows++
		}
	}
	if rows-2 != 21 { // the header and its rule
		t.Errorf("Troubleshooting has %d rows, want 21", rows-2)
	}
	text := flat(releasing(t))
	n := len(readPlatforms(t))
	counts := archivesRE.FindAllStringSubmatch(text, -1)
	if len(counts) == 0 {
		t.Errorf("%s does not count the archives", releasePage)
	}
	for _, c := range counts {
		if c[1] != strconv.Itoa(n) {
			t.Errorf("%s says %q; platforms.txt has %d platforms", releasePage, c[0], n)
		}
	}
	for _, s := range []string{
		fmt.Sprintf("%d archives and `SHA256SUMS`", n),
		"`open-streamer-vX.Y.Z-linux-amd64.tar.gz`",
		"glibc 2.39 or later",
	} {
		if !strings.Contains(text, s) {
			t.Errorf("%s lacks %q", releasePage, s)
		}
	}
}

// TestReleasingWhen: v2 is in main since PR #53, so the page puts no condition on when the flow applies.
func TestReleasingWhen(t *testing.T) {
	text := flat(releasing(t))
	for _, old := range []string{"This procedure applies once", "Until then `main` holds v1"} {
		if strings.Contains(text, old) {
			t.Errorf("%s still says %q, from before PR #53 merged v2 into main", releasePage, old)
		}
	}
	if strings.Contains(text, "M7") {
		t.Errorf("%s still ties the flow to M7", releasePage)
	}
}

// TestReleasingNoReleaseMayBeDraft: promoted.sh's "has no release" also answers a release that is still a draft,
// since the workflow's read-only token sees no drafts (trial facts, T7); the page says so where it quotes it.
func TestReleasingNoReleaseMayBeDraft(t *testing.T) {
	text := flat(releasing(t))
	const want = "Given a tag that has no release, or whose release is still a draft (the workflow's token is read-only and sees no drafts), it fails with `release: vX.Y.Z has no release`."
	if !strings.Contains(text, want) {
		t.Errorf("%s lacks %q", releasePage, want)
	}
}

// TestReleasingDevBuildsAndSharedFiles: the development stamp as the Makefile writes it, and the shared files
// as shared.sha256 lists them.
func TestReleasingDevBuildsAndSharedFiles(t *testing.T) {
	text := flat(releasing(t))
	mk := readText(t, makefilePath)
	for _, pair := range [][2]string{
		{"`v2.0.1-dev+0123456789ab`", "-X main.version=$$v-dev+$$c"},
		{"`-dev+unknown`", "\tc=unknown; \\\n"},
	} {
		if !strings.Contains(text, pair[0]) || !strings.Contains(mk, pair[1]) {
			t.Errorf("%s %q or Makefile %q is missing", releasePage, pair[0], pair[1])
		}
	}
	sums := strings.Fields(readText(t, sharedSumsPath))
	if len(sums) == 0 || len(sums)%2 != 0 {
		t.Fatalf("shared.sha256 is not sha256sum lines")
	}
	for i := 1; i < len(sums); i += 2 {
		if !strings.Contains(text, "`"+sums[i]+"`") {
			t.Errorf("%s does not name the shared file %s", releasePage, sums[i])
		}
	}
	if !strings.Contains(text, "byte for byte") {
		t.Errorf("%s does not say the shared files are the console's byte for byte", releasePage)
	}
}

// TestReadmeNoReleaseCandidates: -rc appears once in the release page, to say there is none (D2), and never in
// README.
func TestReadmeNoReleaseCandidates(t *testing.T) {
	if n := strings.Count(readText(t, readmePath), "-rc"); n != 0 {
		t.Errorf("README names -rc %d times, want 0", n)
	}
	page := flat(releasing(t))
	if n := strings.Count(page, "-rc"); n != 1 {
		t.Errorf("%s names -rc %d times, want 1", releasePage, n)
	}
	if !strings.Contains(page, "There are no release candidates such as `-rc.1`") {
		t.Errorf("%s does not say there are no release candidates", releasePage)
	}
}

// TestClaudeReleases: what a session must know of a release before it looks for the page: CLAUDE.md's command and
// its "Releases" paragraph, which links the page. The page holds the rest: TestReleasingNever its policy,
// TestReleasingNamesJobs the jobs, and TestReleasingGuards the scripts.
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
		"Never push a `v*` tag by hand", "`VERSION`", "merge of `main` into `release`",
		"promoting it is the user's act", "`" + releasePage + "`",
	} {
		if !strings.Contains(para, s) {
			t.Errorf("CLAUDE.md's Releases paragraph lacks %q", s)
		}
	}
}

// TestReleasingGuards: the page says which job runs each script that guards a release, and which test holds the
// shared scripts to the console repository's.
func TestReleasingGuards(t *testing.T) {
	text := flat(releasing(t))
	for _, s := range []string{
		"| `plan` | Runs `scripts/release/plan.sh`", "It runs `scripts/release/publish.sh`", "`shared.test.sh`",
	} {
		if !strings.Contains(text, s) {
			t.Errorf("%s lacks %q", releasePage, s)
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
	m7 := strings.Index(plan, "\n| M7 (")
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
