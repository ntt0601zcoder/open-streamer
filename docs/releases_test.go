package docs_test

// The release notes (R-DC6, Task 21): one page per release under
// releases/, named after its tag, and the refusal F12 in the server's
// release scripts that keeps a version from being released without one.

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// releaseTagRE is a release tag, as internal/docsite reads one: the
// version menu and osdocs build -mode pages take the same form.
var releaseTagRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)

// releaseHeadings are the "##" headings every release page has (R-DC6).
var releaseHeadings = []string{"Highlights", "Changes", "Upgrade guide"}

// releaseUnreleased is the page that collects the changes not released
// yet, relative to docs/.
const releaseUnreleased = "releases/unreleased.md"

// releaseNextIntro opens the paragraph of releases/unreleased.md that
// speaks of the next release and of the bump's rename. The bump deletes it
// from the renamed page (contribute/release.md).
const releaseNextIntro = "These are the notes of the next release"

// releaseHasNextIntro reports whether a line of p's body opens with
// releaseNextIntro.
func releaseHasNextIntro(p page) bool {
	return slices.ContainsFunc(p.lines, func(l string) bool {
		return strings.HasPrefix(strings.TrimSpace(l), releaseNextIntro)
	})
}

// releaseProblems checks the release pages among pages: releases/unreleased.md
// exists with the version "unreleased" and the paragraph about the next
// release; every other page under releases/, _index.md aside, has a version
// and a title equal to its file name, which is a release tag, a YYYY-MM-DD
// date, a description that names the version (so not unreleased.md's,
// which would become the page's meta description), and not that paragraph,
// so a bump that only set the version and the date fails; every one of them, unreleased.md included, is written (no
// stub) and has the three headings; and no version appears twice.
func releaseProblems(pages []page) []string {
	var out []string
	add := func(p page, format string, a ...any) {
		out = append(out, p.path+": "+fmt.Sprintf(format, a...))
	}
	found := false
	seen := map[string]string{}
	for _, p := range pages {
		if !strings.HasPrefix(p.path, "releases/") || path.Base(p.path) == "_index.md" {
			continue
		}
		version, _ := p.front["version"].(string)
		if prev, dup := seen[version]; dup && version != "" {
			add(p, "the version %s is also the version of %s", version, prev)
		}
		seen[version] = p.path
		if isStub(p) {
			add(p, "a release page is never a stub: it holds the notes")
		}
		if p.path == releaseUnreleased {
			found = true
			if version != "unreleased" {
				add(p, "the version is %q, want \"unreleased\"", version)
			}
			if !releaseHasNextIntro(p) {
				add(p, "the page needs its paragraph about the next release, which opens with %q", releaseNextIntro)
			}
		} else {
			name := strings.TrimSuffix(path.Base(p.path), ".md")
			switch {
			case !releaseTagRE.MatchString(name):
				add(p, "the file name %s is not a release tag, vMAJOR.MINOR.PATCH", name)
			case version != name:
				add(p, "the version is %q, want its file name, %s", version, name)
			}
			if title, _ := p.front["title"].(string); title != name {
				add(p, "the title is %q, want its file name, %s", title, name)
			}
			if !releaseDated(p.front["date"]) {
				add(p, "a release page needs a date as YYYY-MM-DD")
			}
			if desc, _ := p.front["description"].(string); !strings.Contains(desc, name) {
				add(p, "the description %q does not name the version %s: the bump replaces unreleased.md's", desc, name)
			}
			if releaseHasNextIntro(p) {
				add(p, "a released page still holds the paragraph about the next release (%q): the bump deletes it", releaseNextIntro)
			}
		}
		var have []string
		for _, h := range headings(p) {
			if h.level == 2 {
				have = append(have, h.text)
			}
		}
		for _, h := range releaseHeadings {
			if !slices.Contains(have, h) {
				add(p, "a release page needs the heading \"## %s\"", h)
			}
		}
	}
	if !found {
		out = append(out, releaseUnreleased+" is missing: the changes since the last release collect there")
	}
	return out
}

// releaseDated reports whether a front matter date is a real YYYY-MM-DD
// date. YAML decodes an unquoted date as a time.Time.
func releaseDated(v any) bool {
	switch d := v.(type) {
	case time.Time:
		return true
	case string:
		_, err := time.Parse(time.DateOnly, d)
		return err == nil && dateRE.MatchString(d)
	default:
		return false
	}
}

// releaseFixture parses one fixture page at rel.
func releaseFixture(t *testing.T, rel, text string) page {
	t.Helper()
	p, err := parsePage(rel, []byte(text))
	if err != nil {
		t.Fatalf("fixture %s: %v", rel, err)
	}
	return p
}

// releaseFixturePage is a release page of version v dated date (none when
// empty) with body.
func releaseFixturePage(v, date, body string) string {
	front := "---\ntitle: " + v + "\ndescription: The changes in " + v + ", and how to upgrade to it.\ntype: release\nversion: " + v + "\n"
	if date != "" {
		front += "date: " + date + "\n"
	}
	return front + "---\n\n" + body
}

const releaseFixtureBody = "## Highlights\n\nX.\n\n## Changes\n\nX.\n\n## Upgrade guide\n\nX.\n"

func TestReleasePages(t *testing.T) {
	for _, msg := range releaseProblems(loadPages(t)) {
		t.Error(msg)
	}

	unreleased := releaseFixturePage("unreleased", "", releaseNextIntro+".\n\n"+releaseFixtureBody)
	good := releaseFixturePage("v2.0.0", "2026-12-14", releaseFixtureBody)
	index := "---\ntitle: Release notes\ndescription: x.\ntype: landing\n---\n\nX.\n"
	for _, tc := range []struct {
		name  string
		pages map[string]string
		want  []string
	}{
		{"unreleased alone", map[string]string{releaseUnreleased: unreleased, "releases/_index.md": index}, nil},
		{"a release beside it", map[string]string{releaseUnreleased: unreleased, "releases/v2.0.0.md": good}, nil},
		{
			"a quoted date",
			map[string]string{releaseUnreleased: unreleased, "releases/v2.0.0.md": releaseFixturePage("v2.0.0", `"2026-12-14"`, releaseFixtureBody)},
			nil,
		},
		{"no unreleased page", map[string]string{"releases/v2.0.0.md": good}, []string{"releases/unreleased.md is missing"}},
		{
			"unreleased with another version",
			map[string]string{releaseUnreleased: strings.Replace(unreleased, "version: unreleased", "version: v2.0.0", 1)},
			[]string{`releases/unreleased.md: the version is "v2.0.0", want "unreleased"`},
		},
		{
			"unreleased without its paragraph",
			map[string]string{releaseUnreleased: releaseFixturePage("unreleased", "", releaseFixtureBody)},
			[]string{"releases/unreleased.md: the page needs its paragraph about the next release"},
		},
		{
			"a bump that set only the version and the date",
			map[string]string{
				releaseUnreleased:    unreleased,
				"releases/v2.0.0.md": strings.Replace(strings.Replace(unreleased, "version: unreleased", "version: v2.0.0\ndate: 2026-12-14", 1), "title: unreleased", "title: Unreleased", 1),
			},
			[]string{`releases/v2.0.0.md: the title is "Unreleased", want its file name, v2.0.0`, "releases/v2.0.0.md: the description", "releases/v2.0.0.md: a released page still holds the paragraph about the next release"},
		},
		{
			"a title that is not the version",
			map[string]string{releaseUnreleased: unreleased, "releases/v2.0.0.md": strings.Replace(good, "title: v2.0.0", "title: v2.0.1", 1)},
			[]string{`releases/v2.0.0.md: the title is "v2.0.1", want its file name, v2.0.0`},
		},
		{
			"a version that is not the file name",
			map[string]string{releaseUnreleased: unreleased, "releases/v2.0.1.md": good},
			[]string{`releases/v2.0.1.md: the version is "v2.0.0", want its file name, v2.0.1`, `releases/v2.0.1.md: the title is "v2.0.0", want its file name, v2.0.1`, `releases/v2.0.1.md: the description "The changes in v2.0.0, and how to upgrade to it." does not name the version v2.0.1`},
		},
		{
			"a file name that is no tag",
			map[string]string{releaseUnreleased: unreleased, "releases/next.md": releaseFixturePage("next", "2026-12-14", releaseFixtureBody)},
			[]string{"releases/next.md: the file name next is not a release tag"},
		},
		{
			"no date",
			map[string]string{releaseUnreleased: unreleased, "releases/v2.0.0.md": releaseFixturePage("v2.0.0", "", releaseFixtureBody)},
			[]string{"releases/v2.0.0.md: a release page needs a date"},
		},
		{
			"a date that is no day",
			map[string]string{releaseUnreleased: unreleased, "releases/v2.0.0.md": releaseFixturePage("v2.0.0", `"2026-13-40"`, releaseFixtureBody)},
			[]string{"releases/v2.0.0.md: a release page needs a date"},
		},
		{
			"a heading missing",
			map[string]string{releaseUnreleased: unreleased, "releases/v2.0.0.md": releaseFixturePage("v2.0.0", "2026-12-14", strings.Replace(releaseFixtureBody, "## Changes", "### Changes", 1))},
			[]string{`releases/v2.0.0.md: a release page needs the heading "## Changes"`},
		},
		{
			"a heading only inside a fence",
			map[string]string{releaseUnreleased: unreleased, "releases/v2.0.0.md": releaseFixturePage("v2.0.0", "2026-12-14", strings.Replace(releaseFixtureBody, "## Highlights\n", "```text\n## Highlights\n```\n", 1))},
			[]string{`releases/v2.0.0.md: a release page needs the heading "## Highlights"`},
		},
		{
			"unreleased as a stub",
			map[string]string{releaseUnreleased: strings.Replace(releaseFixturePage("unreleased", "", releaseNextIntro+".\n"), "---\n\n", "stub: true\n---\n\n", 1)},
			[]string{"releases/unreleased.md: a release page is never a stub", `releases/unreleased.md: a release page needs the heading "## Highlights"`, `"## Changes"`, `"## Upgrade guide"`},
		},
		{
			"a dated page with unreleased.md's description",
			map[string]string{releaseUnreleased: unreleased, "releases/v2.0.0.md": strings.Replace(good, "description: The changes in v2.0.0, and how to upgrade to it.", "description: The changes since the last release, and how to upgrade to them.", 1)},
			[]string{`releases/v2.0.0.md: the description "The changes since the last release, and how to upgrade to them." does not name the version v2.0.0`},
		},
		{
			"a version twice",
			map[string]string{releaseUnreleased: unreleased, "releases/v2.0.0.md": good, "releases/old/v2.0.0.md": good},
			[]string{"the version v2.0.0 is also the version of releases/old/v2.0.0.md"},
		},
	} {
		var pages []page
		for _, rel := range slices.Sorted(maps.Keys(tc.pages)) {
			pages = append(pages, releaseFixture(t, rel, tc.pages[rel]))
		}
		got := releaseProblems(pages)
		if len(got) != len(tc.want) {
			t.Errorf("%s: got %q, want %d problems holding %q", tc.name, got, len(tc.want), tc.want)
			continue
		}
		for i, w := range tc.want {
			if !strings.Contains(got[i], w) {
				t.Errorf("%s: problem %q does not hold %q", tc.name, got[i], w)
			}
		}
	}
}

// F12's message (R-DC6) after the page's name: repo.sh prints
// "release: docs/releases/<v>.md is missing: rename …".
const releaseF12Message = " is missing: rename docs/releases/unreleased.md in the bump pull request"

// releaseNoNotesRowRE is plan.test.sh's row no-notes: an exit code of 1.
var releaseNoNotesRowRE = regexp.MustCompile(`(?m)^want no-notes 1 `)

// releaseF12Problems checks the text of scripts/release/repo.sh and
// scripts/release/plan.test.sh for F12: repo.sh holds F12's message, which
// names docs/releases/, and plan.test.sh runs the row no-notes. A text check
// cannot prove that repo.sh reads the page; the row does, since M6r's
// TestReleaseScripts runs it against a tree without the page.
func releaseF12Problems(repo, planTest string) []string {
	var out []string
	if !strings.Contains(repo, releaseF12Message) {
		out = append(out, "scripts/release/repo.sh does not print F12's message, docs/releases/<v>.md"+releaseF12Message)
	}
	if !releaseNoNotesRowRE.MatchString(planTest) {
		out = append(out, "scripts/release/plan.test.sh has no row no-notes that exits 1")
	}
	return out
}

func TestReleaseChecksNeedNotes(t *testing.T) {
	// The check itself, on texts built for the purpose, whether or not
	// M6r is in the tree.
	repoF12 := "release_checks() {\n\t[ -f \"docs/releases/$1.md\" ] ||\n\t\tfail \"docs/releases/$1.md" + releaseF12Message + "\"\n}\n"
	planF12 := "want ok 0 \"$P\" ''\nwant no-notes 1 '' \"$F12\"\n"
	for _, tc := range []struct {
		name, repo, plan string
		want             int
	}{
		{"F12 in place", repoF12, planF12, 0},
		{"no check", "release_checks() {\n\t:\n}\n", planF12, 1},
		{"another message", strings.Replace(repoF12, "in the bump pull request", "first", 1), planF12, 1},
		{"no row", repoF12, "want ok 0 \"$P\" ''\n", 1},
		{"a row that passes", repoF12, "want no-notes 0 \"$P\" ''\n", 1},
	} {
		if got := releaseF12Problems(tc.repo, tc.plan); len(got) != tc.want {
			t.Errorf("%s: got %q, want %d problems", tc.name, got, tc.want)
		}
	}

	root := repoRoot(t)
	repo, err := os.ReadFile(filepath.Join(root, "scripts", "release", "repo.sh"))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("scripts/release/repo.sh is not in the tree: M6r is not merged in yet, and F12 comes with it (R-DC7's M6r check)")
	}
	if err != nil {
		t.Fatalf("read scripts/release/repo.sh: %v", err)
	}
	planTest, err := os.ReadFile(filepath.Join(root, "scripts", "release", "plan.test.sh"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read scripts/release/plan.test.sh: %v", err)
	}
	for _, msg := range releaseF12Problems(string(repo), string(planTest)) {
		t.Errorf("F12 of the M6c plan (R-DC6) is missing: %s", msg)
	}
}
