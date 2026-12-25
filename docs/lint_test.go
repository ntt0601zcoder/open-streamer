package docs_test

// The docs lint (R-DC4, R-DC5, the M6c pre-flight rulings C4 to C10 and the
// controller's widenings W1 to W4).
// Each rule runs on every page of docs.Source() and on its fixture pages
// under testdata/lint/<rule>/: every page under bad/ must break the rule
// with the message the test names for it, and no page under ok/ may break
// it. A fixture's path below bad/ or ok/ stands for its path below docs/.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/docs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// problem is one finding of a rule: the file's line number (0 for the
// page as a whole) and what is wrong.
type problem struct {
	line int
	msg  string
}

// rule checks one page.
type rule func(p page) []problem

// lintSource runs r on every page of docs.Source() and reports each
// problem as "page:line: message".
func lintSource(t *testing.T, r rule) {
	t.Helper()
	for _, p := range loadPages(t) {
		for _, pr := range r(p) {
			t.Errorf("%s:%d: %s", p.path, pr.line, pr.msg)
		}
	}
}

// lintFixtures runs r on the fixture pages of testdata/lint/<name>/. Each
// page under bad/ must have a problem whose message holds want[its path],
// and want must name every bad page and no other; no page under ok/ may
// have a problem.
func lintFixtures(t *testing.T, name string, r rule, want map[string]string) {
	t.Helper()
	dir := filepath.Join("testdata", "lint", name)
	bad := readPages(t, os.DirFS(filepath.Join(dir, "bad")))
	ok := readPages(t, os.DirFS(filepath.Join(dir, "ok")))
	if len(bad) == 0 || len(ok) == 0 {
		t.Fatalf("%s: a rule needs bad and ok fixtures (%d bad, %d ok)", dir, len(bad), len(ok))
	}
	seen := map[string]bool{}
	for _, p := range bad {
		seen[p.path] = true
		w, has := want[p.path]
		if !has {
			t.Errorf("%s/bad/%s: the test names no expected problem for it", dir, p.path)
			continue
		}
		probs := r(p)
		if !slices.ContainsFunc(probs, func(pr problem) bool { return strings.Contains(pr.msg, w) }) {
			t.Errorf("%s/bad/%s: no problem holding %q; got %v", dir, p.path, w, probs)
		}
	}
	for path := range want {
		if !seen[path] {
			t.Errorf("%s/bad/%s: expected, but no such fixture", dir, path)
		}
	}
	for _, p := range ok {
		for _, pr := range r(p) {
			t.Errorf("%s/ok/%s:%d: %s", dir, p.path, pr.line, pr.msg)
		}
	}
}

// --- Front matter (TestFrontMatter) and slugs (TestSlugs) ---

// frontKeys are the front matter keys a page may set (R-DC4).
var frontKeys = []string{"title", "description", "type", "weight", "audience", "stub", "edit", "version", "date"}

// audiences are the home page's paths.
var audiences = []string{"users", "operators", "developers"}

// sectionTypes are the types each section allows (R-DC4). Build enforces
// the same table (M6c's C15: both run on the same sources in CI).
var sectionTypes = map[string][]string{
	"getting-started": {"tutorial"},
	"tutorials":       {"tutorial"},
	"how-to":          {"how-to"},
	"concepts":        {"concept"},
	"reference":       {"reference"},
	"contribute":      {"how-to", "concept", "reference"},
	"releases":        {"release"},
}

// allowedTypes returns the types the page at rel may have.
func allowedTypes(rel string) []string {
	if rel == "index.md" || path.Base(rel) == "_index.md" {
		return []string{"landing"}
	}
	section, _, ok := strings.Cut(rel, "/")
	if !ok {
		return nil
	}
	return sectionTypes[section]
}

var dateRE = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// frontMatter is TestFrontMatter's rule. A release page has a version, and
// a date unless its version is "unreleased" (C10); no other page has
// either.
func frontMatter(p page) []problem {
	if p.front == nil {
		return []problem{{1, "no front matter: the page must open with a --- block"}}
	}
	var out []problem
	add := func(format string, a ...any) { out = append(out, problem{1, fmt.Sprintf(format, a...)}) }
	for k := range p.front {
		if !slices.Contains(frontKeys, k) {
			add("front matter key %q is not one of %v", k, frontKeys)
		}
	}
	for _, k := range []string{"title", "description"} {
		if s, _ := p.front[k].(string); strings.TrimSpace(s) == "" {
			add("front matter %s is missing or empty", k)
		}
	}
	typ, _ := p.front["type"].(string)
	if allowed := allowedTypes(p.path); !slices.Contains(allowed, typ) {
		add("type %q is not allowed here: want one of %v", typ, allowed)
	}
	if w, has := p.front["weight"]; has {
		if _, ok := w.(int); !ok {
			add("weight %v is not an integer", w)
		}
	}
	if a, has := p.front["audience"]; has {
		list, ok := a.([]any)
		if !ok || len(list) == 0 {
			add("audience must be a non-empty list of %v", audiences)
		}
		for _, v := range list {
			if s, _ := v.(string); !slices.Contains(audiences, s) {
				add("audience %v is not one of %v", v, audiences)
			}
		}
	}
	if s, has := p.front["stub"]; has {
		if _, ok := s.(bool); !ok {
			add("stub %v is not true or false", s)
		}
	}
	if e, has := p.front["edit"]; has {
		if s, _ := e.(string); !strings.HasPrefix(s, "https://") {
			add("edit must be an https address")
		}
	}
	version, hasVersion := p.front["version"]
	date, hasDate := p.front["date"]
	if typ != "release" {
		if hasVersion || hasDate {
			add("only a release page has a version or a date")
		}
		return out
	}
	v, _ := version.(string)
	switch {
	case v == "":
		add("a release page needs a version")
	case v == "unreleased" && hasDate:
		add("the unreleased page has no date")
	case v != "unreleased":
		d := fmt.Sprint(date)
		if t, ok := date.(time.Time); ok {
			d = t.Format(time.DateOnly)
		}
		if _, err := time.Parse(time.DateOnly, d); !hasDate || !dateRE.MatchString(d) || err != nil {
			add("a release page needs a date as YYYY-MM-DD")
		}
	}
	return out
}

func TestFrontMatter(t *testing.T) {
	lintSource(t, frontMatter)
	lintFixtures(t, "front-matter", frontMatter, map[string]string{
		"how-to/no-front-matter.md":       "no front matter",
		"how-to/no-title.md":              "title is missing",
		"how-to/empty-description.md":     "description is missing",
		"how-to/wrong-type.md":            `type "concept" is not allowed`,
		"how-to/unknown-key.md":           `key "tags"`,
		"how-to/bad-audience.md":          "audience admins",
		"how-to/bad-weight.md":            "not an integer",
		"how-to/has-version.md":           "only a release page",
		"how-to/_index.md":                `type "how-to" is not allowed`,
		"releases/v2.0.0.md":              "needs a date",
		"releases/v2.0.1.md":              "needs a date",
		"releases/unreleased.md":          "has no date",
		"releases/no-version.md":          "needs a version",
		"concepts/http-edit.md":           "https address",
		"concepts/stub-not-bool.md":       "not true or false",
		"getting-started/how-to-typed.md": `type "how-to" is not allowed`,
	})
}

// TestFrontMatterBroken: a front matter that is not closed, or is not a
// mapping, fails to load.
func TestFrontMatterBroken(t *testing.T) {
	for _, src := range []string{"---\ntitle: x\n", "---\n- a\n---\nbody\n"} {
		if _, err := parsePage("how-to/x.md", []byte(src)); err == nil {
			t.Errorf("%q parsed", src)
		}
	}
	p, err := parsePage("how-to/x.md", []byte("---\n---\nbody\n"))
	if err != nil || len(p.front) != 0 || p.first != 3 {
		t.Errorf("an empty front matter: %+v, %v", p, err)
	}
}

var (
	slugRE    = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	releaseRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)
)

// slugProblem is TestSlugs' rule (R-DC2) for the file at rel: every
// directory and the file's name without its extension is a slug, except
// index.md at the top, every _index.md, and releases/<tag>.md.
func slugProblem(rel string) string {
	segs := strings.Split(rel, "/")
	for i, s := range segs {
		last := i == len(segs)-1
		name := s
		if last {
			name = strings.TrimSuffix(s, path.Ext(s))
		}
		switch {
		case last && rel == "index.md", last && s == "_index.md" && i > 0:
		case last && i == 1 && segs[0] == "releases" && path.Ext(s) == ".md" && releaseRE.MatchString(name):
		case !slugRE.MatchString(name):
			return fmt.Sprintf("%q is not a slug (lower-case words joined by single hyphens)", s)
		}
	}
	return ""
}

func TestSlugs(t *testing.T) {
	walk := func(fsys fs.FS, each func(rel string)) {
		t.Helper()
		err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				each(name)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	walk(docs.Source(), func(rel string) {
		if msg := slugProblem(rel); msg != "" {
			t.Errorf("%s: %s", rel, msg)
		}
	})
	want := map[string]string{
		"how-to/Enable-TLS.md":     `"Enable-TLS.md"`,
		"how-to/enable_tls.md":     `"enable_tls.md"`,
		"how-to/enable--tls.md":    `"enable--tls.md"`,
		"Reference/x.md":           `"Reference"`,
		"releases/v2.0.md":         `"v2.0.md"`,
		"releases/v2.0.0-.md":      `"v2.0.0-.md"`,
		"how-to/v2.0.0.md":         `"v2.0.0.md"`,
		"how-to/sub/_index_x.md":   `"_index_x.md"`,
		"_index.md":                `"_index.md"`,
		"concepts/img/Diagram.svg": `"Diagram.svg"`,
	}
	seen := 0
	walk(os.DirFS("testdata/lint/slugs/bad"), func(rel string) {
		seen++
		if w, ok := want[rel]; !ok {
			t.Errorf("slugs/bad/%s: the test names no expected problem for it", rel)
		} else if got := slugProblem(rel); !strings.Contains(got, w) {
			t.Errorf("slugs/bad/%s: problem %q, want one holding %q", rel, got, w)
		}
	})
	if seen != len(want) {
		t.Errorf("slugs/bad holds %d fixtures, want %d", seen, len(want))
	}
	walk(os.DirFS("testdata/lint/slugs/ok"), func(rel string) {
		if msg := slugProblem(rel); msg != "" {
			t.Errorf("slugs/ok/%s: %s", rel, msg)
		}
	})
}

// --- Code blocks (TestFencesHaveLanguage) ---

// fenceInfos are the info strings a fence may have (R-DC4).
var fenceInfos = []string{
	"sh", "yaml config", "yaml fragment", "yaml stream", "yaml other",
	"json", "json stream", "text", "http", "go", "ini", "console",
}

// fenceLanguages is TestFencesHaveLanguage's rule: every fence has an info
// string from fenceInfos, is closed and is indented less than 4 spaces,
// and no "~~~" fence is used, since pkg/markdown renders those as text
// (C8).
func fenceLanguages(p page) []problem {
	var out []problem
	list, in := scanFences(p)
	for _, f := range list {
		info := strings.Join(strings.Fields(f.info), " ")
		switch {
		case info == "yaml":
			out = append(out, problem{f.line, "a yaml fence names its kind: yaml config, fragment, stream or other"})
		case !slices.Contains(fenceInfos, info):
			out = append(out, problem{f.line, fmt.Sprintf("fence info %q is not one of %q", f.info, fenceInfos)})
		}
		if f.unclosed {
			out = append(out, problem{f.line, "the fence is never closed"})
		}
		if f.indent >= 4 {
			out = append(out, problem{f.line, "a fence indented 4 or more spaces renders as text: indent it less"})
		}
	}
	for i, l := range p.lines {
		if in[i] == outside && strings.HasPrefix(strings.TrimLeft(unquote(l), " \t"), "~~~") {
			out = append(out, problem{p.lineNo(i), "a ~~~ fence is not supported: open it with three backticks"})
		}
	}
	return out
}

func TestFencesHaveLanguage(t *testing.T) {
	lintSource(t, fenceLanguages)
	lintFixtures(t, "fences", fenceLanguages, map[string]string{
		"how-to/no-language.md":         `fence info ""`,
		"how-to/python.md":              `fence info "python"`,
		"how-to/yaml-alone.md":          "names its kind",
		"how-to/yaml-unknown.md":        `fence info "yaml file"`,
		"how-to/sh-extra.md":            `fence info "sh session"`,
		"how-to/unclosed.md":            "never closed",
		"how-to/tilde.md":               "~~~ fence",
		"how-to/indented-fence.md":      "indented 4 or more spaces",
		"how-to/callout-no-language.md": `fence info ""`,
	})
}

// --- Raw HTML (TestNoRawHTML) ---

var (
	tagStartRE    = regexp.MustCompile(`^<[A-Za-z/!?]`)
	autolinkRE    = regexp.MustCompile(`^<https://[^\s<>]*>`)
	placeholderAt = regexp.MustCompile(`^<([a-z][a-z0-9-]*)>`)
)

// rawHTML is TestNoRawHTML's rule: no "<" that starts a tag outside code.
// An https autolink, a placeholder of the style guide's table and a "<"
// escaped with a backslash are not tags.
func rawHTML(p page) []problem {
	var out []problem
	for _, l := range proseLines(p) {
		s := l.text
		for i := 0; i < len(s); i++ {
			if s[i] != '<' || (i > 0 && s[i-1] == '\\') || !tagStartRE.MatchString(s[i:]) {
				continue
			}
			rest := s[i:]
			if autolinkRE.MatchString(rest) {
				continue
			}
			if m := placeholderAt.FindStringSubmatch(rest); m != nil && isPlaceholder(m[1]) {
				continue
			}
			end := strings.IndexByte(rest, '>')
			if end < 0 || end > 40 {
				end = min(len(rest), 40) - 1
			}
			out = append(out, problem{l.line, fmt.Sprintf("raw HTML %q outside code", rest[:end+1])})
		}
	}
	return out
}

func TestNoRawHTML(t *testing.T) {
	lintSource(t, rawHTML)
	lintFixtures(t, "raw-html", rawHTML, map[string]string{
		"how-to/script.md":     `"<script>"`,
		"how-to/div.md":        `"<div class=\"x\">"`,
		"how-to/comment.md":    `"<!-- hidden -->"`,
		"how-to/closing.md":    `"</p>"`,
		"how-to/self-close.md": `"<br/>"`,
		"how-to/not-a-ph.md":   `"<secret>"`,
	})
}

// --- Placeholders and example values (TestExampleValues) ---

// docsIterations is the iteration count of <password-hash> and of every
// config the docs tests parse (config.Options.RequiredIterations).
const docsIterations = 1000

// docsConfigFile is where the docs tests say the config file lives, for
// config.CheckPaths: the install layout's (R-DC5).
const docsConfigFile = "/etc/openstreamer/openstreamer.yaml"

// placeholders maps each placeholder of the style guide's table to the
// value the docs tests substitute for it (R-DC4).
var placeholders = map[string]string{
	"<password-hash>":  auth.NewHash("docs-example-pw", []byte("docs-example-salt"), docsIterations).String(),
	"<password>":       "docs-example-pw",
	"<user>":           "ops",
	"<token>":          "docs-example-token",
	"<token-secret>":   strings.Repeat("k", 32),
	"<srt-passphrase>": "docs-example-passphrase",
	"<hook-secret>":    strings.Repeat("w", 32),
	"<header-value>":   "Bearer docs-example",
	"<version>":        "v2.0.0",
	"<sha256>":         strings.Repeat("0", 64),
	"<arch>":           "amd64",
	"<stream>":         "demo",
	"<name>":           "demo",
	"<mount>":          "movies",
	"<path>":           "clips/a.mp4",
	"<label>":          "720p",
	"<app>":            "live",
	"<prefix>":         "cams",
	"<seg>":            "cam1",
	"<id>":             "s1",
	"<file>":           "index.m3u8",
	"<scheme>":         "rtmp",
}

// isPlaceholder reports whether <word> is in the placeholder table.
func isPlaceholder(word string) bool {
	_, ok := placeholders["<"+word+">"]
	return ok
}

// substitute replaces every placeholder of s by its value.
func substitute(s string) string {
	pairs := make([]string, 0, 2*len(placeholders))
	for k, v := range placeholders {
		pairs = append(pairs, k, v)
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// The example values of R-DC5 and C4 (the style guide's example-values
// table, TestPlaceholdersMatchStyleGuide).
var (
	allowedNets  = []string{"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "233.252.0.0/24", "2001:db8::/32"}
	allowedAddrs = []string{"127.0.0.1", "::1", "0.0.0.0", "::"}
	allowedHosts = []string{"localhost", "example.net", "example.com", "example.org"}
	projectURLs  = []string{"https://github.com/ntt0601zcoder/open-streamer", "https://ntt0601zcoder.github.io/open-streamer/"}
	installPaths = []string{
		"/etc/openstreamer/", "/var/lib/openstreamer/", "/srv/media/", "/usr/local/bin/",
		"/usr/local/lib/openstreamer/", "/etc/systemd/system/openstreamer.service", "/dev/null",
	}
	urlPaths = []string{"/api/v1/", "/live/", "/dvr/", "/console/", "/docs/", "/metrics", "/healthz", "/debug/pprof/"}
	// systemDirs are the roots that vod.path refuses (W4). Each passes bare
	// only: with nothing after its name, not even a slash.
	systemDirs   = []string{"/etc", "/sys", "/proc", "/boot", "/dev", "/run", "/root"}
	refusedPaths = []string{"/home/", "/Users/", "/root/", "~/", `C:\`}
	// homeDirs are the home directories of refusedPaths, as homeRE names
	// them.
	homeDirs = []string{"/home/", "/Users/", "/root/"}
)

// exampleValueKinds is the example-values table by its first column.
func exampleValueKinds() map[string][]string {
	return map[string][]string{
		"Networks":           allowedNets,
		"Addresses":          allowedAddrs,
		"Hosts":              allowedHosts,
		"Project URLs":       projectURLs,
		"File paths":         installPaths,
		"URL paths":          urlPaths,
		"System directories": systemDirs,
		"Refused paths":      refusedPaths,
	}
}

// noHostSchemes are the URL schemes whose authority names no host:
// copy:// names a stream, publish:// has none, file:// is a path, and
// movies:// is the VOD mount that <mount> stands for. A VOD URL is written
// as <mount>://<path>, which no scheme pattern matches, or with the movies
// mount; under any other scheme the authority is judged as a host.
var noHostSchemes = []string{"copy", "publish", "file", "movies"}

// valueLine is one line of text the value rules read.
type valueLine struct {
	line  int
	text  string
	curl  bool // part of a curl command
	fence int  // the fence the line belongs to, counted from 1; 0 outside fences
}

var (
	linkDestRE = regexp.MustCompile(`\]\([^)\s]*\)`)
	autolinkIn = regexp.MustCompile(`<https://[^\s<>]*>`)
)

// valueText returns the text the value rules read (R-DC4's "What the value
// rules read"): all is every body line and the title and description; free
// is all with the destinations of prose links and autolinks removed (C5);
// code is the code spans and the fence bodies. The rows of the style
// guide's example-values table are left out: they are the rules' own
// definitions.
func valueText(p page) (all, free, code []valueLine) {
	skip := map[int]bool{}
	if p.path == "contribute/style-guide.md" {
		for _, t := range tables(p) {
			if slices.Contains(t.under, "Example values") {
				for l := t.line; l <= t.line+1+len(t.rows); l++ {
					skip[l] = true
				}
			}
		}
	}
	for _, k := range []string{"title", "description"} {
		if s, ok := p.front[k].(string); ok {
			all = append(all, valueLine{line: 1, text: s, curl: strings.Contains(s, "curl")})
			free = append(free, all[len(all)-1])
		}
	}
	_, in := scanFences(p)
	curl, continued := false, false
	inside, quoted, fenceNo := false, false, 0
	for i, l := range p.lines {
		n := p.lineNo(i)
		if skip[n] {
			continue
		}
		switch in[i] {
		case fenceLine:
			curl, continued = false, false
			if inside = !inside; inside {
				fenceNo++
				quoted = unquote(l) != l
			}
		case codeLine:
			if quoted {
				l = unquote(l)
			}
			curl = strings.Contains(l, "curl") || continued && curl
			continued = strings.HasSuffix(strings.TrimSpace(l), `\`)
			v := valueLine{line: n, text: l, curl: curl, fence: fenceNo}
			all, free, code = append(all, v), append(free, v), append(code, v)
		default:
			c := strings.Contains(l, "curl")
			all = append(all, valueLine{line: n, text: l, curl: c})
			stripped := autolinkIn.ReplaceAllString(linkDestRE.ReplaceAllString(l, "]()"), "<>")
			free = append(free, valueLine{line: n, text: stripped, curl: c})
			for _, s := range spans(l) {
				code = append(code, valueLine{line: n, text: s, curl: strings.Contains(s, "curl")})
			}
		}
	}
	return all, free, code
}

// exampleValues is TestExampleValues' rule. A generated page (edit set)
// gets the IP, host and secret rules only (R-DC4).
func exampleValues(p page) []problem {
	all, free, code := valueText(p)
	generated := isGenerated(p)
	var out []problem
	add := func(line int, format string, a ...any) {
		out = append(out, problem{line, fmt.Sprintf(format, a...)})
	}
	for _, v := range all {
		for _, msg := range ipProblems(v.text) {
			add(v.line, "%s", msg)
		}
		for _, msg := range secretProblems(v) {
			add(v.line, "%s", msg)
		}
		if generated {
			continue
		}
		for _, msg := range pathProblems(v.text, v.fence == 0) {
			add(v.line, "%s", msg)
		}
		for _, m := range placeholderRE.FindAllStringSubmatch(v.text, -1) {
			if !isPlaceholder(m[1]) {
				add(v.line, "placeholder <%s> is not in the style guide's placeholder table", m[1])
			}
		}
	}
	for _, v := range free {
		for _, msg := range longTokenProblems(v.text) {
			add(v.line, "%s", msg)
		}
	}
	for _, v := range code {
		for _, msg := range hostProblems(v.text) {
			add(v.line, "%s", msg)
		}
	}
	out = append(out, keyProblems(code)...)
	return out
}

// placeholderRE is an angle-bracket word, escaped or not: "<stream>" or
// "\<stream\>".
var placeholderRE = regexp.MustCompile(`\\?<([A-Za-z][A-Za-z0-9_.-]*)\\?>`)

var (
	ipv4RE = regexp.MustCompile(`[0-9]{1,3}(?:\.[0-9]{1,3}){3}(?:/[0-9]{1,2})?`)
	ipv6RE = regexp.MustCompile(`[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*(?:/[0-9]{1,3})?`)
)

// wordRune reports whether r is an ASCII letter, a digit or "_".
func wordRune(r rune) bool { return r < utf8.RuneSelf && wordByte(byte(r)) }

// wordByte reports whether c is a letter, a digit or "_".
func wordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// ipProblems names the IP addresses and networks of s outside the allowed
// ones. Each candidate goes through net.ParseIP or net.ParseCIDR; one
// that does not parse is no address.
func ipProblems(s string) []string {
	var out []string
	for _, loc := range ipv4RE.FindAllStringIndex(s, -1) {
		before, after := byte(' '), byte(' ')
		if loc[0] > 0 {
			before = s[loc[0]-1]
		}
		if loc[1] < len(s) {
			after = s[loc[1]]
		}
		if wordByte(before) || before == '.' || after >= '0' && after <= '9' ||
			after == '.' && loc[1]+1 < len(s) && s[loc[1]+1] >= '0' && s[loc[1]+1] <= '9' {
			continue
		}
		if msg := ipProblem(s[loc[0]:loc[1]]); msg != "" {
			out = append(out, msg)
		}
	}
	for _, loc := range ipv6RE.FindAllStringIndex(s, -1) {
		if loc[0] > 0 && wordByte(s[loc[0]-1]) || loc[1] < len(s) && wordByte(s[loc[1]]) {
			continue
		}
		c := strings.TrimRight(s[loc[0]:loc[1]], ".")
		if strings.HasSuffix(c, ":") && !strings.HasSuffix(c, "::") {
			c = c[:len(c)-1]
		}
		if msg := ipProblem(c); msg != "" {
			out = append(out, msg)
		}
	}
	return out
}

// ipProblem judges one candidate: "" when it is no address or an allowed
// one.
func ipProblem(c string) string {
	if strings.Contains(c, "/") {
		ip, n, err := net.ParseCIDR(c)
		if err != nil {
			return ""
		}
		ones, bits := n.Mask.Size()
		for _, a := range allowedNets {
			_, an, _ := net.ParseCIDR(a)
			aOnes, aBits := an.Mask.Size()
			if aBits == bits && ones >= aOnes && an.Contains(ip) {
				return ""
			}
		}
		return fmt.Sprintf("network %s is not in a documentation range", c)
	}
	ip := net.ParseIP(c)
	if ip == nil {
		return ""
	}
	for _, a := range allowedAddrs {
		if ip.Equal(net.ParseIP(a)) && strings.Contains(a, ":") == strings.Contains(c, ":") {
			return ""
		}
	}
	for _, a := range allowedNets {
		_, an, _ := net.ParseCIDR(a)
		if an.Contains(ip) {
			return ""
		}
	}
	return fmt.Sprintf("address %s is not in a documentation range", c)
}

var (
	// homeRE is a home directory anywhere it is not a directory below
	// another one, which only a letter or a digit before its "/" makes it:
	// file:///home/x, 2>/root/x, x|/home/x, ../home/x and ./root/x included.
	homeRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9])(/home/|/Users/|/root/)`)
	// relHomeRE is a home directory without its leading "/", where it is
	// not the end of a longer name or path: home/alice/x.
	relHomeRE = regexp.MustCompile("(?:^|[^A-Za-z0-9._/~-])((?:home|Users|root)/[^\\s\"'`)\\],;|])")
	// tildeRE is "~/" anywhere it is not the end of a longer name.
	tildeRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9/~])~/`)
	driveRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9])[A-Za-z]:\\`)
	// cidrSuffixRE is a network's prefix length, as in 2001:db8::/48.
	cidrSuffixRE = regexp.MustCompile(`^/[0-9]{1,3}$`)
	// placeholderEndRE is a placeholder, escaped or not, that ends the text.
	placeholderEndRE = regexp.MustCompile(`\\?<([a-z][a-z0-9-]*)\\?>$`)
	// routeWordRE is a placeholder as a route holds it (W3): escaped on
	// both sides or on neither.
	routeWordRE = regexp.MustCompile(`(?:<([a-z][a-z0-9-]*)>|\\<([a-z][a-z0-9-]*)\\>)$`)
	// closeTagRE is the rest of an XML closing tag after its "<": /MPD>.
	closeTagRE = regexp.MustCompile(`^/[A-Za-z][A-Za-z0-9:._-]*>$`)
	// dotSegmentRE is a "." or ".." segment of a path. A "." that ends the
	// path is a sentence's full stop. A dot may be written %2e.
	dotSegmentRE = regexp.MustCompile(`(?i)/(?:\.|%2e){2}(?:[/:?#]|$)|/(?:\.|%2e)[/:?#]|/%2e$`)
	// braceWordRE is a shell variable or a route parameter in braces that
	// ends the text, and shebangRE the "#!" that opens a script.
	braceWordRE = regexp.MustCompile(`\$?\{[A-Za-z_][\w-]*\}$`)
	shebangRE   = regexp.MustCompile("(?:^|[\\s\"'`])#!$")
)

// pathStops are the bytes that end a path: white space, a quote, and the
// closing punctuation of a sentence, a list or a pipe. Each of them is also
// a byte a path may start after (TestPathStopsStartPaths), so nothing that
// ends one path hides the next.
const pathStops = " \t\n\f\r\"'`)],;|"

// pathOpeners are the bytes after which a "/" plainly opens a path: white
// space, a quote, an opening bracket, and the "=", ",", ":", ">" and "|"
// of a command or a list. After one of them, and at the start of the text,
// even a path of marks alone is judged (joins).
const pathOpeners = " \t\n\f\r\"'`(=[,:>|"

// pathEnd is the length of the path that starts s.
func pathEnd(s string) int {
	if i := strings.IndexAny(s, pathStops); i >= 0 {
		return i
	}
	return len(s)
}

// pathInside reports whether a "/" after the text before is part of a longer
// path or word, so that it starts no absolute path:
//   - after a letter or a digit (and/or, example.net/x, a/b), unless they
//     are a command's one-letter option, as in -o/tmp/x;
//   - after "/", and after one or two dots (./x, ../x), unless the dots
//     are glued to a placeholder, as in <prefix>./tmp/x;
//   - after a variable or a parameter in braces (${DIR}/x, {name}/x);
//   - after a script's "#!" (#!/bin/sh).
//
// After anything else, and at the start of the text, it starts one.
func pathInside(before string) bool {
	n := len(before)
	if n == 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(before)
	switch {
	case unicode.IsLetter(r) || unicode.IsDigit(r):
		return !shortOption(before)
	case r == '/':
		return true
	case r == '.':
		word := strings.TrimRight(before, ".")
		return n-len(word) <= 2 && !placeholderEndRE.MatchString(word)
	case r == '}':
		return braceWordRE.MatchString(before)
	case r == '!':
		return shebangRE.MatchString(before)
	}
	return false
}

// shortOption reports whether before ends with a command's one-letter
// option, as in -o.
func shortOption(before string) bool {
	n := len(before)
	return n >= 2 && before[n-2] == '-' && isLetter(before[n-1]) && (n == 2 || !isLetter(before[n-3]) && !isDigit(before[n-3]))
}

// What a "/" joins without starting a path (joins). Each pattern on the
// text before the "/" ends there, and each one on the candidate is the
// whole of it.
var (
	// slashOptionRE is an option after the "/": the --help of -h/--help.
	slashOptionRE = regexp.MustCompile(`^/--?[A-Za-z][A-Za-z-]*[.:]*$`)
	// groupEndRE is text in parentheses that holds no "/", or a link's
	// destination; slashGroupRE is "(" or "[" after the "/", with no
	// further "/": (HLS)/(DASH) and [a](x.md)/[b](y.md).
	groupEndRE   = regexp.MustCompile(`(?:\([^()/]*\)|\]\([^()\s]*\))$`)
	slashGroupRE = regexp.MustCompile(`^/[(\[][^/]*$`)
	// substEndRE is a command substitution that holds no "/", and
	// slashNameRE one file name after the "/": $(pwd)/openstreamer.yaml.
	substEndRE  = regexp.MustCompile(`\$\([^()/]*\)$`)
	slashNameRE = regexp.MustCompile(`^/[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	// refLeadRE is a $ref key and the "#" that opens its JSON pointer, and
	// slashPointerRE a pointer into a schema document:
	// $ref: '#/components/schemas/Stream'.
	refLeadRE      = regexp.MustCompile(`\$ref["']?[ \t]*:[ \t]*["']#$`)
	slashPointerRE = regexp.MustCompile(`^/(?:components|definitions|\$defs)(?:/[A-Za-z0-9_-]+)*[.:]*$`)
	// percentEndRE and slashPercentRE are the two sides of 50%/50%.
	percentEndRE   = regexp.MustCompile(`[0-9]%$`)
	slashPercentRE = regexp.MustCompile(`^/[0-9]+(?:\.[0-9]+)?%[.:]*$`)
	// slashWordRE is one word after the "/", in emphasis or not: the DASH
	// of **HLS**/DASH and the **b** of **a**/**b**.
	slashWordRE = regexp.MustCompile(`^/\**[A-Za-z0-9-]+\**[.:]*$`)
	// namelessRE is a candidate that holds no letter, digit or dot: the /*
	// of "Accept: */*" and the /- of +/-.
	namelessRE = regexp.MustCompile(`^[^\pL\pN.]*$`)
	// wordPairRE is a relative home directory that is two words of a
	// sentence: the home/landing page.
	wordPairRE = regexp.MustCompile(`^(?:home|Users|root)/[A-Za-z]+[.:]*$`)
)

// joins reports whether the "/" that opens the candidate c, after the text
// before, joins two pieces of text and starts no path. Each form is one
// that prose or a command writes, and none leaves a path with a second "/"
// unread:
//   - an option and its other spelling: -h/--help;
//   - two texts in parentheses, or two links: (HLS)/(DASH);
//   - one name below a command's output: $(pwd)/openstreamer.yaml;
//   - a pointer into a schema document under $ref:
//     '#/components/schemas/Stream';
//   - two percentages: 50%/50%;
//   - a word after bold or italic text: **HLS**/DASH;
//   - marks alone, glued to a mark before them: */* and +/-.
func joins(before, c string) bool {
	switch {
	case before != "" && strings.IndexByte(pathOpeners, before[len(before)-1]) < 0 && namelessRE.MatchString(c):
	case shortOption(before) && slashOptionRE.MatchString(c):
	case groupEndRE.MatchString(before) && slashGroupRE.MatchString(c):
	case substEndRE.MatchString(before) && slashNameRE.MatchString(c):
	case refLeadRE.MatchString(before) && slashPointerRE.MatchString(c):
	case percentEndRE.MatchString(before) && slashPercentRE.MatchString(c):
	case closesEmphasis(before) && slashWordRE.MatchString(c):
	default:
		return false
	}
	return true
}

// closesEmphasis reports whether before ends with the "*" run that closes
// bold or italic text: the run is glued to the text before it, and the same
// run opens that text earlier.
func closesEmphasis(before string) bool {
	text := strings.TrimRight(before, "*")
	run := before[len(text):]
	if run == "" || text == "" || strings.IndexByte(" \t", text[len(text)-1]) >= 0 {
		return false
	}
	return strings.Contains(text, run)
}

// unmarked returns the candidate c without the emphasis markers that close
// it, when the same markers open it before its "/": the path of **/etc** is
// /etc, and the one of _/srv/media_ is /srv/media. The markers open it only
// at the start of the text or after something that is no word.
func unmarked(before, c string) string {
	for _, mark := range []string{"*", "_"} {
		lead := strings.TrimRight(before, mark)
		run := before[len(lead):]
		if run == "" || lead != "" && (wordByte(lead[len(lead)-1]) || lead[len(lead)-1] == '*') {
			continue
		}
		if t := strings.TrimRight(c, ".:"); strings.HasSuffix(t, run) {
			return strings.TrimSuffix(t, run) + c[len(t):]
		}
	}
	return c
}

// inSpan reports whether the byte at i of the prose line s is in a code
// span.
func inSpan(s string, i int) bool {
	return slices.ContainsFunc(codeSpans(s), func(c span) bool { return c.start <= i && i < c.end })
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool  { return c >= '0' && c <= '9' }

// routeWord returns where the placeholder that ends s starts, when it is
// one a route may hold (W3): a placeholder of the style guide's table,
// escaped on both sides or on neither, and not glued to a letter, a digit, a
// "<" or a "\" before it. So a<id>, <<prefix>, <prefix\> and \<prefix> are
// none.
func routeWord(s string) (start int, ok bool) {
	m := routeWordRE.FindStringSubmatchIndex(s)
	if m == nil || !isPlaceholder(s[max(m[2], m[4]):max(m[3], m[5])]) {
		return 0, false
	}
	if m[0] > 0 {
		if c := s[m[0]-1]; isLetter(c) || isDigit(c) || c == '<' || c == '\\' {
			return 0, false
		}
	}
	return m[0], true
}

// routeTail reports whether tail, the text from a placeholder's "/" to the
// end of its path, is the rest of a route (W3): placeholders (routeWord)
// joined by "/", and then nothing, one more "/", or a query or a fragment
// that holds no "/". n is the length of that route, without the query.
func routeTail(tail string) (n int, ok bool) {
	route := strings.TrimRight(tail, ".:")
	n = len(tail)
	if i := strings.IndexAny(tail, "?#"); i >= 0 {
		if strings.Contains(tail[i:], "/") {
			return 0, false
		}
		route, n = tail[:i], i
	}
	segs := strings.Split(route, "/")
	for i, seg := range segs {
		if seg == "" && i == len(segs)-1 {
			continue
		}
		if start, ok := routeWord(seg); !ok || start != 0 {
			return 0, false
		}
	}
	return n, true
}

// pathCandidates returns the absolute paths of s, each from a "/" that
// starts one (pathInside) to its end (pathEnd). A "/" inside a path that
// starts another, as in /srv/media/x:/tmp/y, gives that one too.
//
// A "/" directly after the closing ">" of a placeholder of the style
// guide's table starts no path when the placeholder is a route's
// (routeWord) and a route follows (W3, routeTail): <prefix>/<seg> and
// <app>/<name> are route shapes, not file paths. With anything else after
// it, it starts one: <prefix>/tmp/x is judged as /tmp/x. Inside a path such
// a "/" goes on with it: /live/<stream>/x.
//
// Two or more "/" give the path after them, as one "/" does: scheme:///p,
// a URL with an empty authority, is the path /p, and //tmp/x is /tmp/x. The
// "//" of a URL's authority (scheme://host/p) and a "//" with no "/" after
// its first word, a comment's, are given as they are, and are no path.
//
// A "/" that joins two pieces of text gives no path (joins), and a path in
// bold or italics is given without the markers that close it (unmarked).
func pathCandidates(s string) []string {
	var out []string
	inner := 0 // the end of the last path found
	for i := 0; i < len(s); i++ {
		if s[i] != '/' || pathInside(s[:i]) {
			continue
		}
		end := i + pathEnd(s[i:])
		if ph := placeholderEndRE.FindStringSubmatch(s[:i]); ph != nil && isPlaceholder(ph[1]) {
			if i < inner {
				continue
			}
			if _, ok := routeWord(s[:i]); ok {
				if n, ok := routeTail(s[i+1 : end]); ok {
					i += n
					continue
				}
			}
		}
		if i > 0 && s[i-1] == '<' && closeTagRE.MatchString(s[i:end]) {
			continue
		}
		if joins(s[:i], s[i:end]) {
			continue
		}
		c := unmarked(s[:i], s[i:end])
		if rest := strings.TrimLeft(c, "/"); len(c)-len(rest) >= 2 {
			authority := i > 0 && s[i-1] == ':' && len(c)-len(rest) == 2
			if !authority && (len(c)-len(rest) > 2 || strings.Contains(rest, "/")) {
				c = "/" + rest
			}
		}
		out = append(out, c)
		inner = max(inner, end)
	}
	return out
}

// pathProblems names the absolute paths of s outside the install layout
// and the server's URL paths (R-DC5, C7), every path with a "." or ".."
// segment, and every home directory, "~/" and drive letter. A home
// directory is found wherever it is not a directory below another one: after
// a placeholder, after "./" and "../", and without its leading "/" where a
// word starts. A URL with an empty authority (file:///p) is judged as its
// path (pathCandidates); a bare system directory (systemDirs, W4) passes,
// and nothing below one does on that account. prose says that s is a line
// outside the fences: there, outside a code span, a home directory's name
// and one word after a "/" are two words of a sentence (wordPairRE).
func pathProblems(s string, prose bool) []string {
	var out []string
	if tildeRE.MatchString(s) {
		out = append(out, "a ~/ path is refused: use the install layout")
	}
	if m := driveRE.FindString(s); m != "" {
		out = append(out, "a drive letter path is refused: use the install layout")
	}
	home := func(p string) {
		msg := fmt.Sprintf("path %s is in a home directory: use the install layout", strings.TrimRight(p, ".:"))
		if !slices.Contains(out, msg) {
			out = append(out, msg)
		}
	}
	for _, re := range []*regexp.Regexp{homeRE, relHomeRE} {
		for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
			p := s[m[2] : m[2]+pathEnd(s[m[2]:])]
			if re == relHomeRE && prose && wordPairRE.MatchString(p) && !inSpan(s, m[2]) {
				continue
			}
			home(p)
		}
	}
	for _, c := range pathCandidates(s) {
		whole := c
		c = strings.TrimRight(c, ".:")
		switch {
		case strings.HasPrefix(c, "//"), c == "/", cidrSuffixRE.MatchString(c):
			continue
		case slices.ContainsFunc(homeDirs, func(h string) bool { return strings.HasPrefix(c, h) }):
			home(c)
			continue
		case dotSegmentRE.MatchString(whole):
			out = append(out, fmt.Sprintf("path %s holds a . or .. segment: write the path without it", whole))
			continue
		case slices.Contains(systemDirs, c):
			continue
		}
		ok := slices.ContainsFunc(slices.Concat(installPaths, urlPaths), func(a string) bool {
			return c == a || c == strings.TrimSuffix(a, "/") || strings.HasSuffix(a, "/") && strings.HasPrefix(c, a)
		})
		if !ok {
			out = append(out, fmt.Sprintf("path %s is outside the install layout and the server's URL paths", c))
		}
	}
	return out
}

// urlPart is a URL found in text.
type urlPart struct {
	full, scheme, userinfo, host string
}

var urlRE = regexp.MustCompile("([A-Za-z][A-Za-z0-9+.-]*)://([^\\s\"'`]*)")

// authority is the text of s, what follows a URL's "://", up to the first
// "/", "?" or "#".
func authority(s string) string {
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		return s[:i]
	}
	return s
}

// urls returns the URLs of s.
func urls(s string) []urlPart {
	ms := urlRE.FindAllStringSubmatch(s, -1)
	out := make([]urlPart, 0, len(ms))
	for _, m := range ms {
		u := urlPart{full: m[0], scheme: strings.ToLower(m[1])}
		auth := authority(m[2])
		// A password may hold "/", "?" or "#" as it is written, which ends
		// the authority early. So the user information is everything
		// before the URL's last "@", wherever that is.
		if i := strings.LastIndexByte(m[2], '@'); i >= 0 {
			auth = m[2][:i+1] + authority(m[2][i+1:])
		}
		auth = strings.TrimRight(auth, ")>].,;")
		if i := strings.LastIndexByte(auth, '@'); i >= 0 {
			u.userinfo, auth = auth[:i], auth[i+1:]
		}
		switch {
		case strings.HasPrefix(auth, "["):
			if i := strings.IndexByte(auth, ']'); i > 0 {
				auth = auth[1:i]
			}
		case strings.Count(auth, ":") == 1:
			auth, _, _ = strings.Cut(auth, ":")
		}
		u.host = strings.TrimSuffix(strings.ToLower(auth), ".")
		out = append(out, u)
	}
	return out
}

var hostPortRE = regexp.MustCompile("(?:^|[\\s\"'(=\\[,@`])([A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)+):[0-9]{1,5}(?:[^0-9.]|$)")

// hostProblems names the hosts of code text s that are not example hosts
// (R-DC5, C4): in a URL of any scheme but noHostSchemes, outside the
// project's URL prefixes, and in a host and port. Only a dotted name, an IP
// address or localhost is a host, and an IP address is ipProblems' to
// judge.
func hostProblems(s string) []string {
	var out []string
	for _, u := range urls(s) {
		if slices.Contains(noHostSchemes, u.scheme) ||
			slices.ContainsFunc(projectURLs, func(p string) bool { return strings.HasPrefix(u.full, p) }) {
			continue
		}
		if msg := hostProblem(u.host); msg != "" {
			out = append(out, msg)
		}
	}
	for _, m := range hostPortRE.FindAllStringSubmatch(s, -1) {
		if msg := hostProblem(strings.ToLower(m[1])); msg != "" {
			out = append(out, msg)
		}
	}
	return out
}

// hostProblem judges one host.
func hostProblem(host string) string {
	if host == "" || strings.Contains(host, "<") || !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return ""
	}
	for _, a := range allowedHosts {
		if host == a || strings.HasSuffix(host, "."+a) {
			return ""
		}
	}
	return fmt.Sprintf("host %s is not an example host (example.net, example.com, example.org)", host)
}

var (
	pemRE  = regexp.MustCompile(`-----BEGIN`)
	hashRE = regexp.MustCompile(`pbkdf2-sha256\$[0-9]+\$([^$\s]*)`)
	// pairRE is the name of a name=value pair, a URL query's, a flag's or a
	// shell assignment's, with its "=": the whole run before the "=", so
	// that the dashes of --token= hide no name (pairName). valueRE is the
	// value after it. A pair inside another one's value, as in
	// url=rtmp://example.net/live?token=x, is a pair too.
	pairRE  = regexp.MustCompile(`([A-Za-z0-9_-]+)=`)
	valueRE = regexp.MustCompile("^[^\\s&\"'`)\\],;]*")
	// optionRE is a command's option: --password. Its value is the next
	// word, which the match leaves unread, so that the white space before the
	// next option is still that option's lead: in "-v --password hunter2"
	// both options are found.
	optionRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])--?([A-Za-z][A-Za-z0-9_-]*)`)
	// keyRE is a YAML or JSON key and its value, quoted or not.
	keyRE    = regexp.MustCompile("(?:^|[\\s{,\\[-])[\"']?([A-Za-z][A-Za-z0-9_-]*)[\"']?[ \t]*:[ \t]*[\"']?(\\$\\{[A-Za-z_]\\w*\\}|[^\\s\"',}\\]#]*)")
	basicRE  = regexp.MustCompile(`\bBasic\s+([A-Za-z0-9+/]+={0,2})(?:[^A-Za-z0-9+/=]|$)`)
	authzRE  = regexp.MustCompile("(?i)\\bauthorization[\"']?\\s*:\\s*[\"']?([^\\s\"'`]*)(?:[ \t]+([^\\s\"'`]*))?")
	curlURE  = regexp.MustCompile("(?:^|\\s)(?:-u|--user)(?:\\s+|=)?['\"]?([^\\s'\"`]+)")
	filledRE = regexp.MustCompile(`^(\\?<[a-z][a-z0-9-]*\\?>|\$[A-Za-z_]\w*|\$\{[A-Za-z_]\w*\})$`)
	// plainRE is a value that holds no secret: a YAML or JSON bool or null.
	plainRE = regexp.MustCompile(`^(true|false|null|~)$`)
	// intRE is a decimal integer, which only a size or a duration may hold
	// under a secret name.
	intRE = regexp.MustCompile(`^-?[0-9]+$`)
	// blockRE is a YAML block scalar's indicator: its text is on the next
	// lines.
	blockRE = regexp.MustCompile(`^[|>][+-]?[0-9]?[+-]?$`)
	// nestedRE opens a line that is structure, not a scalar: a list item or
	// a key.
	nestedRE = regexp.MustCompile(`^(?:-(?:\s|$)|["']?[A-Za-z_][\w-]*["']?\s*:(?:\s|$))`)
	schemeRE = regexp.MustCompile(`^[A-Za-z]+$`)
)

// filled reports whether the whole value v is a placeholder (escaped or
// not) or a shell variable ($NAME or ${NAME}), so no secret.
func filled(v string) bool { return filledRE.MatchString(v) }

// userinfoFilled reports whether a URL's or curl -u's user information is
// placeholders or shell variables: a user, and a password after a colon.
// With mask, which the URL rule sets, the password may also be exactly
// redact.Mask (W2): a response shows a URL's write-only password that way.
// The user is never the mask.
func userinfoFilled(v string, mask bool) bool {
	user, pw, ok := strings.Cut(v, ":")
	return filled(user) && (!ok || filled(pw) || mask && pw == redact.Mask)
}

// flagValues are the values of a query flag (W1): a name=value pair that
// holds exactly one of them is no secret, as in the API's ?secrets=1. A
// YAML or JSON key (keyProblems) gets no such pass.
var flagValues = []string{"0", "1", "true", "false"}

// valueEnds reports whether rest, the text after a pair's value, leaves that
// value as it was read: nothing, a space, the next query pair, or a closing
// quote (quoteEnds), each after closing punctuation or none. So the 1 of
// secret=1,234 is no flag, and neither is the 1 of secret=1"x, which a shell
// reads as 1x. With entry, the next entry of a JSON object may follow the
// closing quote too (jsonNextRE).
func valueEnds(rest string, entry bool) bool {
	t := strings.TrimLeft(rest, ")],;")
	return t == "" || strings.IndexByte(" \t\n\f\r&", t[0]) >= 0 || quoteEnds(t) || entry && jsonNext(t)
}

// jsonNextRE is the quote that closes a JSON string, the punctuation that
// closes collections, a comma, and the quote that opens the next string.
var jsonNextRE = regexp.MustCompile(`^"[}\]]*,[ \t]*"`)

// jsonNext reports whether t opens with the quote that closes a JSON
// string, before the next entry of its object: "…?token=<token>","name":.
func jsonNext(t string) bool {
	m := jsonNextRE.FindStringIndex(t)
	return m != nil && entryRE.MatchString(t[m[1]-1:])
}

// quoteEnds reports whether t opens with a closing quote or backtick that
// ends its text: after it only closing punctuation and the closing quotes
// of enclosing texts may come, each kind of quote once, to the end or to
// white space. A quote that comes twice opens a new text, as the second one
// of secret=1"" does; a run of backticks is one, as it closes a code span.
// The "*" that closes bold or italic text around a code span is closing
// punctuation too.
func quoteEnds(t string) bool {
	seen := ""
	for i := range len(t) {
		switch c := t[i]; {
		case c == '`' && i > 0 && t[i-1] == '`':
		case strings.IndexByte("\"'`", c) >= 0 && strings.IndexByte(seen, c) < 0:
			seen += string(c)
		case strings.IndexByte(")]},;.:*", c) >= 0 && seen != "":
		default:
			return seen != "" && strings.IndexByte(" \t\n\f\r", c) >= 0
		}
	}
	return seen != ""
}

// entryRE opens the next entry of a flow mapping: a key, quoted or not.
var entryRE = regexp.MustCompile(`^["']?[A-Za-z_][\w.-]*["']?[ \t]*:`)

// pairName is the name in run, the text before a pair's "=": the run
// without the dashes, underscores and digits it opens with, as in --token,
// _PASSWORD and 2password.
func pairName(run string) string { return strings.TrimLeft(run, "-_0123456789") }

// flagValue reports whether v, a pair's value followed by rest, is a
// flag's.
func flagValue(v, rest string) bool {
	return slices.Contains(flagValues, v) && valueEnds(rest, false)
}

// quotedValue returns the text of the quoted string that s opens with, up
// to its closing quote or the end of s, what follows that quote, and
// whether the quote is closed.
func quotedValue(s string) (val, rest string, closed bool) {
	if i := strings.IndexByte(s[1:], s[0]); i >= 0 {
		return s[1 : 1+i], s[2+i:], true
	}
	return s[1:], "", false
}

// isQuote reports whether c opens a quoted value.
func isQuote(c byte) bool { return c == '"' || c == '\'' }

// keyEnds reports whether rest, the text after a key's value, leaves that
// value as it was read: nothing, a comment, a closing quote (quoteEnds), or a
// flow collection's punctuation before one of those. A second word, as in
// "password: true hunter2", or text glued to the value, as in
// "password: true,hunter2", "secret: xxxxx#x" and `password: true"x"`,
// makes it another value.
//
// After a comma alone only the next entry of a flow mapping may come, a
// key: "password: true, hunter2" is one plain scalar. After a closing "}"
// or "]" more words may come only when the text before the key opens a
// flow collection (open): "password: true} hunter2" is one scalar too.
//
// empty says that the value is an unquoted empty one, which a comment may
// follow directly. flowValue says that it opens a flow collection of its
// own, whose entries follow it.
func keyEnds(rest string, empty, flowValue, open bool) bool {
	const quotes = "\"'`"
	t := strings.TrimLeft(rest, " \t")
	if t == "" || (t != rest || empty) && t[0] == '#' {
		return true
	}
	flow := strings.TrimLeft(t, ",}]")
	punct := t[:len(t)-len(flow)]
	if flowValue {
		// The entries of the value's own collection follow.
		if punct == "" {
			return strings.ContainsRune(quotes, rune(t[0]))
		}
		return flow == "" || strings.ContainsRune(" \t"+quotes, rune(flow[0]))
	}
	next := strings.TrimLeft(flow, " \t")
	switch {
	case punct == "":
		return quoteEnds(t) || jsonNext(t)
	case flow == "":
		return true
	case strings.ContainsRune(quotes, rune(flow[0])):
		return strings.ContainsAny(punct, "}]") && quoteEnds(flow) || entryRE.MatchString(flow)
	case next == flow:
		// The next item of a flow sequence, with no space after the comma:
		// {"secret":"xxxxx"},{"name":…}. Its keys are read on their own.
		return open && strings.ContainsAny(punct, "}]") && strings.HasSuffix(punct, ",") && strings.ContainsRune("{[", rune(flow[0]))
	case next == "" || next[0] == '#':
		return true
	case strings.ContainsAny(punct, "}]"):
		return open
	}
	return entryRE.MatchString(next)
}

// flowOpen reports whether s, the text before a key, opens a flow
// collection that it does not close.
func flowOpen(s string) bool {
	return strings.Count(s, "{")+strings.Count(s, "[") > strings.Count(s, "}")+strings.Count(s, "]")
}

// secretProblems names what in v looks like a real secret (R-DC4, C6, C8).
// The messages do not repeat the value.
func secretProblems(v valueLine) []string {
	var out []string
	s := v.text
	if pemRE.MatchString(s) {
		out = append(out, "secret: a PEM block")
	}
	for _, m := range hashRE.FindAllStringSubmatch(s, -1) {
		if m[1] != "" && !filled(m[1]) {
			out = append(out, "secret: a password hash: write <password-hash>")
		}
	}
	for _, m := range pairRE.FindAllStringSubmatchIndex(s, -1) {
		run := s[m[2]:m[3]]
		name, judged := pairName(run), pairName(run)
		// Behind the dashes of an option a "-" in the name is read as "_",
		// as optionName reads it: --token-ttl=60 names a duration.
		option := strings.HasPrefix(run, "-")
		if option {
			judged = strings.ReplaceAll(name, "-", "_")
		}
		// The quote before the name, which closes a quoted "name=".
		var before byte
		if m[2] > 0 {
			before = s[m[2]-1]
		}
		val := valueRE.FindString(s[m[1]:])
		if option && countOption(name, val, s[m[1]+len(val):]) {
			continue
		}
		if secretName(judged) && pairSecret(name, s[m[1]:], before, v.fence > 0, option) {
			out = append(out, fmt.Sprintf("secret: a %s= value: write a placeholder", strings.ToLower(name)))
		}
	}
	for _, m := range optionRE.FindAllStringSubmatchIndex(s, -1) {
		name, arg := s[m[2]:m[3]], strings.TrimLeft(s[m[1]:], " \t")
		// The value is the next word: an option glued to other text has
		// none. The next option, a line's continuation and a redirect are no
		// value either.
		if !optionName(name) || arg == "" || arg == s[m[1]:] ||
			strings.ContainsRune(`-\<>|`, rune(arg[0])) && !filled(valueRE.FindString(arg)) {
			continue
		}
		if sourceOptions[strings.ToLower(name)] {
			// openssl's -passin pass:<password>: the word after "pass:".
			arg = strings.TrimLeft(strings.TrimPrefix(arg, "pass:"), " \t")
		}
		if optionTalk(arg, v.fence > 0) || countOption(name, valueRE.FindString(arg), arg[len(valueRE.FindString(arg)):]) {
			continue
		}
		if pairSecret(name, arg, 0, v.fence > 0, true) {
			out = append(out, fmt.Sprintf("secret: a %s value after its option: write a placeholder", strings.ToLower(name)))
		}
	}
	for _, m := range basicRE.FindAllStringSubmatch(s, -1) {
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
			if b, err := enc.DecodeString(m[1]); err == nil && bytes.Contains(b, []byte(":")) {
				out = append(out, "secret: Basic credentials")
				break
			}
		}
	}
	for _, m := range authzRE.FindAllStringSubmatch(s, -1) {
		cred := m[1]
		if schemeRE.MatchString(m[1]) {
			cred = m[2]
		}
		if cred != "" && !filled(cred) {
			out = append(out, "secret: an Authorization value: write <header-value> or a scheme and <token>")
		}
	}
	if v.curl {
		for _, m := range curlURE.FindAllStringSubmatch(s, -1) {
			if strings.Contains(m[1], ":") && !userinfoFilled(m[1], false) {
				out = append(out, "secret: curl -u with a user and password: write <user>:<password>")
			}
		}
	}
	for _, u := range urls(s) {
		if u.userinfo != "" && !userinfoFilled(u.userinfo, true) {
			out = append(out, "secret: user information in a URL: write <user>:<password>")
		}
	}
	return out
}

// pairSecret reports whether s, the text after the "=" of a pair with the
// secret name, or after an option of that name, holds a value that is
// refused. before is the byte before the name, or 0. fence says that the
// text is a code block's, and option that the name is behind an option's
// dashes.
func pairSecret(name, s string, before byte, fence, option bool) bool {
	val := valueRE.FindString(s)
	rest := s[len(val):]
	// A quote directly after the "=" opens the value. The same quote
	// before the name closes a quoted "name=" instead.
	switch {
	case val != "" || rest == "":
	case quotedVarRE.MatchString(rest):
		// A shell's single quote that closes the text before the value,
		// and the variable in double quotes glued to it: '…?token='"$TOKEN".
		m := quotedVarRE.FindStringSubmatch(rest)
		val, rest = m[1], rest[len(m[0]):]
	case isQuote(rest[0]) && before != rest[0]:
		val, rest, _ = quotedValue(rest)
	case rest[0] == '`' && fence:
		// In a code block a backtick opens a command substitution,
		// judged as its $(…) form.
		val, rest, _ = quotedValue(rest)
		val = "$(" + val
	}
	if flagValue(val, rest) {
		return false
	}
	if m := linkCloseRE.FindString(rest); m != "" && !fence && (m == rest || strings.IndexByte(" \t", rest[len(m)]) >= 0) {
		// In prose a value may end a link's text, in a code span or not:
		// [token=<token>](x.md). The link's destination and a sentence's
		// punctuation after it are no part of the value. A flag's value
		// gets no such pass (W1).
		rest = rest[len(m):]
	}
	// An option's digest with its algorithm before it:
	// --hash=sha256:<sha256>.
	if digest, ok := strings.CutPrefix(val, "sha256:"); ok && option && filled(digest) {
		val = digest
	}
	// A value that is no secret must also end where it was read:
	// "token=true,x" and "token=<token>,x" hold another value. After a
	// shell variable a ";" ends the command: TOKEN=$T;export TOKEN.
	ends := valueEnds(rest, true) || strings.HasPrefix(val, "$") && filled(val) && strings.HasPrefix(rest, ";")
	return literalSecret(name, val, false) || !ends
}

// linkCloseRE is the end of a link whose text ends here, with the backtick
// of a code span before it or not, its destination, and the punctuation of
// a sentence after it.
var linkCloseRE = regexp.MustCompile("^`?\\]\\([^)\\s]*\\)[.,;:]*")

// quotedVarRE is the single quote that closes a shell text, and a variable
// in double quotes glued to it.
var quotedVarRE = regexp.MustCompile(`^'"(\$[A-Za-z_]\w*|\$\{[A-Za-z_]\w*\})"`)

// sourceOptions are openssl's options that say where a password comes
// from: -passin pass:<password>. The word after "pass:" is the value.
var sourceOptions = map[string]bool{"passin": true, "passout": true}

// sourceLeadRE is one of sourceOptions before its value, so that the
// "pass:" of that value is no YAML key (keyProblems).
var sourceLeadRE = regexp.MustCompile(`(?:^|\s)-pass(?:in|out)[ \t]+$`)

// talkRE is a word that follows an option's name in a sentence about that
// option: "Use --token to pass it."
var talkRE = regexp.MustCompile(`^(?:to|and|or|is|as|for|with|in|on|of|the|a|an)(?:[ \t]|$)`)

// optionTalk reports whether arg, the text after an option in prose, opens
// with a word of a sentence and not with the option's value. A code block
// gets no such pass.
func optionTalk(arg string, fence bool) bool { return !fence && talkRE.MatchString(arg) }

// countRE is a number of at most three digits.
var countRE = regexp.MustCompile(`^[0-9]{1,3}$`)

// countOption reports whether the option name with the value val, followed
// by rest, takes a small number and no secret: ffmpeg's -pass 2 and sort's
// --key=2. Only these two names, exactly, behind an option's dashes.
func countOption(name, val, rest string) bool {
	return (name == "pass" || name == "key") && countRE.MatchString(val) && valueEnds(rest, false)
}

// optionName reports whether name, an option before a next word, is a
// secret's that takes that word as its value: secretName, with "-" read as
// "_" (--token-ttl), for another reason than ending in "key", and not
// ending in "stdin". An option such as openssl's -newkey or -key takes an
// algorithm or a file, and --password-stdin takes nothing. The two key
// options of keyOptions take a secret, and are read.
func optionName(name string) bool {
	n := strings.ReplaceAll(strings.ToLower(name), "-", "_")
	if !secretName(n) || strings.HasSuffix(n, "stdin") {
		return false
	}
	return slices.Contains(keyOptions, strings.ReplaceAll(n, "_", "")) ||
		!strings.HasSuffix(n, "key") || secretName(strings.TrimRight(strings.TrimSuffix(n, "key"), "_"))
}

// keyOptions are the options ending in "key" whose next word is a secret:
// --api-key and --stream-key, with or without the "-" or "_". A bare --key
// is not one: it usually names a key file.
var keyOptions = []string{"apikey", "streamkey"}

// notSecretSuffixes end the names that redact.SecretName matches but the
// server uses for no secret: an ID, a time, a duration, a file's path
// (token_id, token_expires_at, max_token_ttl_sec, password_file).
var notSecretSuffixes = []string{"_id", "_at", "_sec", "_ttl", "_file"}

// secretName reports whether name is one that redact.SecretName matches
// and notSecretSuffixes do not end.
func secretName(name string) bool {
	n := strings.ToLower(name)
	return redact.SecretName(n) &&
		!slices.ContainsFunc(notSecretSuffixes, func(s string) bool { return strings.HasSuffix(n, s) })
}

// literalSecret reports whether v, the value of the secret name, is a
// literal secret. It is none of: empty, filled, the redaction mask the
// server shows for a secret, a command substitution other than echo or
// printf, a path of the install layout, a bool or null, an integer under a
// name ending _size, or, with flow, a flow collection ([ or {). Only an
// unquoted YAML or JSON value is one: a quoted value and a pair's value that
// open with a bracket are text.
func literalSecret(name, v string, flow bool) bool {
	switch {
	case v == "", filled(v), v == redact.Mask, plainRE.MatchString(v),
		flow && (strings.HasPrefix(v, "[") || strings.HasPrefix(v, "{")),
		intRE.MatchString(v) && strings.HasSuffix(strings.ToLower(name), "_size"),
		slices.ContainsFunc(installPaths, func(a string) bool { return strings.HasPrefix(v, a) }):
		return false
	case strings.HasPrefix(v, "$("):
		// The command is the name that opens the substitution, with or
		// without a directory: $(echo x), $(/bin/echo x), $(echo"x").
		text := strings.TrimPrefix(v, "$(")
		cmd := text
		if i := strings.IndexFunc(text, func(r rune) bool { return !wordRune(r) && !strings.ContainsRune("./-", r) }); i >= 0 {
			cmd = text[:i]
		}
		if cmd == "" {
			// No command name: only a redirect, $(</etc/openstreamer/x),
			// or a variable as the command, $($CMD), prints no literal.
			return !strings.HasPrefix(text, "<") && !strings.HasPrefix(text, "$")
		}
		return slices.Contains([]string{"echo", "printf"}, path.Base(cmd))
	}
	return true
}

// keyProblems names the YAML and JSON keys of code lines that hold a
// literal secret (secretName, literalSecret), as problems. Comment lines
// are skipped, and an Authorization key is authzRE's. A quoted value is read
// to its closing quote. A key with no value on its line, or a block scalar's
// indicator, is judged by the next non-blank line of its fence, unless that
// line is a list item or a key. A value that is no secret must also be the
// whole value (keyEnds), unless it opens a command substitution.
func keyProblems(code []valueLine) []problem {
	var out []problem
	for i, v := range code {
		s := v.text
		if t := strings.TrimSpace(s); strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") {
			continue
		}
		for _, m := range keyMatches(s) {
			name, val, rest := s[m[2]:m[3]], s[m[4]:m[5]], s[m[5]:]
			if strings.EqualFold(name, "authorization") || !secretName(name) {
				continue
			}
			if name == "pass" && sourceLeadRE.MatchString(s[:m[2]]) {
				// openssl's -passin pass:<password>: the option rule's.
				continue
			}
			quoted := isQuote(s[m[4]-1])
			if quoted {
				var closed bool
				val, rest, closed = quotedValue(s[m[4]-1:])
				// An opening quote that ends the line: the text is on the
				// next lines, as a key's with no value is.
				quoted = closed || val != ""
			}
			after := strings.TrimSpace(rest)
			switch {
			case quoted:
			case (val == "" || blockRE.MatchString(val)) && (after == "" || strings.HasPrefix(after, "#")) && v.fence > 0:
				next := nextLine(code, i)
				if next == "" || val == "" && nestedRE.MatchString(next) {
					continue
				}
				val, rest, quoted = strings.Trim(next, `"'`), "", isQuote(next[0])
			}
			// A command substitution's words go on after its first one.
			flowValue := !quoted && (strings.HasPrefix(val, "[") || strings.HasPrefix(val, "{"))
			whole := strings.HasPrefix(val, "$(") || keyEnds(rest, val == "" && !quoted, flowValue, flowOpen(s[:m[2]]))
			if literalSecret(name, val, !quoted) || !whole {
				out = append(out, problem{v.line, fmt.Sprintf("secret: the key %s holds a value: write a placeholder", name)})
			}
		}
	}
	return out
}

// keyMatches returns keyRE's matches in s, in the order of the text: the
// ones FindAllStringSubmatchIndex gives, and the ones it skips. A value that
// opens a flow collection hides the first key inside, since the "{" or "["
// that keyRE took as the value is that key's lead: {"outputs":{"srt_passphrase":…}}
// and targets: [{secret: …}]. So the text is searched again from such a
// value's start.
func keyMatches(s string) [][]int {
	out := keyRE.FindAllStringSubmatchIndex(s, -1)
	seen := map[int]bool{}
	for _, m := range out {
		seen[m[2]] = true
	}
	for i := 0; i < len(out); i++ {
		from := out[i][4]
		if v := s[from:out[i][5]]; !strings.HasPrefix(v, "{") && !strings.HasPrefix(v, "[") || isQuote(s[from-1]) {
			continue
		}
		m := keyRE.FindStringSubmatchIndex(s[from:])
		if m == nil || seen[m[2]+from] {
			continue
		}
		for j := range m {
			m[j] += from
		}
		seen[m[2]] = true
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b []int) int { return a[2] - b[2] })
	return out
}

// nextLine is the next non-blank line after code[i] in the same fence,
// trimmed, or "".
func nextLine(code []valueLine, i int) string {
	for j := i + 1; j < len(code) && code[j].fence == code[i].fence; j++ {
		if t := strings.TrimSpace(code[j].text); t != "" {
			return t
		}
	}
	return ""
}

var (
	longRE = regexp.MustCompile(`[A-Za-z0-9+/_=-]{32,}`)
	hexRE  = regexp.MustCompile(`[0-9a-f]{32,}`)
)

// longTokenProblems names the runs of s that look like a key or a digest
// (R-DC4): 32 or more of [A-Za-z0-9+/_=-] holding a digit, an upper-case
// and a lower-case letter, or 32 or more lower-case hexadecimal digits.
func longTokenProblems(s string) []string {
	var out []string
	for _, m := range longRE.FindAllString(s, -1) {
		if strings.ContainsAny(m, "0123456789") && strings.ContainsFunc(m, isUpper) && strings.ContainsFunc(m, isLower) {
			out = append(out, fmt.Sprintf("secret: a run of %d characters that looks like a key: use a placeholder", len(m)))
		}
	}
	for _, m := range hexRE.FindAllString(s, -1) {
		out = append(out, fmt.Sprintf("secret: a run of %d hexadecimal digits: write <sha256> or a placeholder", len(m)))
	}
	return out
}

func isUpper(r rune) bool { return r >= 'A' && r <= 'Z' }
func isLower(r rune) bool { return r >= 'a' && r <= 'z' }

func TestExampleValues(t *testing.T) {
	lintSource(t, exampleValues)
	lintFixtures(t, "values", exampleValues, map[string]string{
		"how-to/ip-private.md":          "address 10.0.0.1",
		"how-to/ip-public.md":           "address 8.8.8.8",
		"how-to/ip-v6-public.md":        "address 2001:4860::1",
		"how-to/ip-v6-link-local.md":    "address fe80::1",
		"how-to/network-private.md":     "network 10.0.0.0/8",
		"how-to/host-url.md":            "host live.realhost.tv",
		"how-to/host-port.md":           "host media.realhost.tv",
		"how-to/host-github-other.md":   "host github.com",
		"how-to/path-home.md":           "path /home/alice/x.yaml is in a home directory",
		"how-to/path-users.md":          "path /Users/alice/x is in a home directory",
		"how-to/path-root.md":           "path /root/x is in a home directory",
		"how-to/path-tilde.md":          "a ~/ path",
		"how-to/path-drive.md":          "drive letter",
		"how-to/path-tmp.md":            "path /tmp/x.yaml is outside",
		"how-to/long-token.md":          "run of 43 characters",
		"how-to/hex-digest.md":          "run of 64 hexadecimal digits",
		"how-to/pem.md":                 "a PEM block",
		"how-to/curl-user.md":           "curl -u",
		"how-to/curl-continued.md":      "curl -u",
		"how-to/password-hash.md":       "a password hash",
		"how-to/token-query.md":         "a token= value",
		"how-to/basic.md":               "Basic credentials",
		"how-to/authorization.md":       "an Authorization value",
		"how-to/undefined-ph.md":        "placeholder <secret>",
		"how-to/escaped-ph.md":          "placeholder <epoch>",
		"how-to/userinfo.md":            "user information in a URL",
		"how-to/generated-ip.md":        "address 10.0.0.1",
		"how-to/generated-secret.md":    "user information in a URL",
		"how-to/title-ip.md":            "address 8.8.4.4",
		"how-to/prose-link-userinfo.md": "user information in a URL",
		"contribute/style-guide.md":     "path /home/alice is in a home directory",
		// Fix round 1.
		"how-to/authz-quoted-yaml.md":    "an Authorization value",
		"how-to/authz-single-quoted.md":  "an Authorization value",
		"how-to/authz-json.md":           "an Authorization value",
		"how-to/query-passphrase.md":     "a passphrase= value",
		"how-to/key-srt-passphrase.md":   "the key srt_passphrase",
		"how-to/key-secret.md":           "the key secret",
		"how-to/key-token-secret.md":     "the key token_secret",
		"how-to/key-json-password.md":    "the key password",
		"how-to/key-quoted-value.md":     "the key streamkey",
		"how-to/path-file-url-home.md":   "path /home/alice/film.mp4 is in a home directory",
		"how-to/path-redirect-root.md":   "path /root/err.log is in a home directory",
		"how-to/path-pipe-home.md":       "path /home/alice/bin/tool is in a home directory",
		"how-to/path-file-url-tmp.md":    "path /tmp/film.mp4 is outside",
		"how-to/callout-fence-host.md":   "host media.realhost.tv",
		"how-to/host-tcp.md":             "host media.realhost.tv",
		"how-to/host-rist.md":            "host media.realhost.tv",
		"how-to/host-vod-other-mount.md": "host film.mp4",
		"how-to/partial-placeholder.md":  "a token= value",
		"how-to/curl-partial-ph.md":      "curl -u",
		"how-to/curl-no-space.md":        "curl -u",
		"how-to/userinfo-partial.md":     "user information in a URL",
		// Fix round 2.
		"how-to/key-int-passphrase.md": "the key srt_passphrase",
		"how-to/key-block-secret.md":   "the key secret",
		"how-to/key-next-line.md":      "the key token_secret",
		"how-to/key-folded.md":         "the key password",
		"how-to/subst-echo.md":         "a token= value",
		"how-to/subst-printf.md":       "a password= value",
		// The controller's widenings W1 to W4: the nearest forms that
		// still fail.
		"how-to/w1-flag-two-digits.md":  "a secret= value",
		"how-to/w1-flag-word.md":        "a token= value",
		"how-to/w1-flag-continued.md":   "a secret= value",
		"how-to/w1-key-flag.md":         "the key srt_passphrase",
		"how-to/w2-literal-user.md":     "user information in a URL",
		"how-to/w2-literal-password.md": "user information in a URL",
		"how-to/w2-curl-mask.md":        "curl -u",
		"how-to/w3-space-home.md":       "path /home/alice/x is in a home directory",
		"how-to/w3-real-boundary.md":    "path /srv/other/<seg> is outside",
		"how-to/w3-placeholder-home.md": "path /home/alice/x is in a home directory",
		"how-to/w3-colon-inside.md":     "path /tmp/y is outside",
		"how-to/w4-below-root.md":       "path /root/notes.txt is in a home directory",
		"how-to/w4-below-etc.md":        "path /etc/passwd is outside",
		"how-to/w4-trailing-slash.md":   "path /etc/ is outside",
		// The widenings' fix round 1. W3: a "/" after a placeholder starts
		// no path only when a route follows.
		"how-to/w3-route-home-below.md":  "path /x/home/alice/secret is outside",
		"how-to/w3-route-dotdot-home.md": "path /home/alice/x is in a home directory",
		"how-to/w3-route-dot-home.md":    "path /home/alice/x is in a home directory",
		"how-to/w3-route-file-path.md":   "path /tmp/x is outside",
		"how-to/w3-route-system-file.md": "path /etc/passwd is outside",
		"how-to/w3-route-dotdot.md":      "path /../etc/shadow holds a . or .. segment",
		"how-to/w3-redirect-in.md":       "path /tmp/sorted.txt is outside",
		// W4: what ends a bare system directory starts the next path.
		"how-to/w4-semicolon-after.md": "path /shadow is outside",
		"how-to/w4-paren-after.md":     "path /shadow is outside",
		"how-to/w4-bracket-after.md":   "path /x is outside",
		// A quoted pair value.
		"how-to/pair-double-quoted.md": "a openstreamer_admin_password= value",
		"how-to/pair-single-quoted.md": "a openstreamer_admin_password= value",
		"how-to/pair-quoted-words.md":  "a password= value",
		// A URL password that holds "/", "?" or "#".
		"how-to/userinfo-hash.md":       "user information in a URL",
		"how-to/userinfo-slash.md":      "user information in a URL",
		"how-to/userinfo-question.md":   "user information in a URL",
		"how-to/userinfo-at-in-path.md": "user information in a URL",
		// Home directories behind dot segments and without a leading "/".
		"how-to/path-dotdot-home.md":         "path /home/alice/x is in a home directory",
		"how-to/path-dot-home.md":            "path /home/alice/x is in a home directory",
		"how-to/path-install-dotdot-home.md": "path /home/alice/x is in a home directory",
		"how-to/path-install-dotdot.md":      "path /etc/openstreamer/../shadow holds a . or .. segment",
		"how-to/path-relative-home.md":       "path home/alice/x is in a home directory",
		// Where a path starts.
		"how-to/path-after-star.md":       "path /tmp/x is outside",
		"how-to/path-after-underscore.md": "path /tmp/x is outside",
		"how-to/path-after-brace.md":      "path /tmp/x} is outside",
		"how-to/path-after-hyphen.md":     "path /tmp/x is outside",
		"how-to/path-after-plus.md":       "path /tmp/x is outside",
		"how-to/path-after-semicolon.md":  "path /tmp/x is outside",
		"how-to/path-after-paren.md":      "path /tmp/x is outside",
		"how-to/path-after-at.md":         "path /tmp/body.json is outside",
		"how-to/path-short-option.md":     "path /tmp/x is outside",
		"how-to/path-redirect-in.md":      "path /tmp/x is outside",
		"how-to/path-inside-path.md":      "path /tmp/y is outside",
		"how-to/path-escaped-slash.md":    "path /tmp/x is outside",
		"how-to/path-tilde-redirect.md":   "a ~/ path",
		// A value that is no secret, with more after it.
		"how-to/pair-plain-continued.md":       "a token= value",
		"how-to/pair-placeholder-continued.md": "a token= value",
		"how-to/pair-bracket.md":               "a password= value",
		"how-to/pair-backtick-echo.md":         "a password= value",
		"how-to/key-plain-continued.md":        "the key password",
		"how-to/key-second-word.md":            "the key password",
		"how-to/key-mask-comment-glued.md":     "the key secret",
		"how-to/key-quoted-comma.md":           "the key password",
		"how-to/key-quoted-bracket.md":         "the key password",
		// The widenings' fix round 2. A pair's name behind dashes, an
		// underscore or a digit, a pair inside another one's value, and an
		// option with its value as the next word.
		"how-to/pair-option-dashes.md":        "a token= value",
		"how-to/pair-option-dashes-quoted.md": "a token= value",
		"how-to/pair-option-one-dash.md":      "a secret= value",
		"how-to/pair-underscore-lead.md":      "a password= value",
		"how-to/pair-digit-lead.md":           "a token= value",
		"how-to/pair-inside-value.md":         "a token= value",
		"how-to/option-value.md":              "a password value after its option",
		"how-to/option-value-quoted.md":       "a token value after its option",
		// W1 and every value that is no secret: text glued to the quote
		// that closes it.
		"how-to/w1-flag-quote-glued.md":          "a secret= value",
		"how-to/w1-flag-quote-comma.md":          "a secret= value",
		"how-to/w1-url-quote-glued.md":           "a secrets= value",
		"how-to/pair-placeholder-quote-glued.md": "a token= value",
		"how-to/pair-quoted-name-glued.md":       "a password= value",
		// W3: a path in a route's query or fragment, and a placeholder that
		// is glued to a word or escaped on one side.
		"how-to/w3-route-query-path.md":    "path /<seg>?x/home/alice/y is outside",
		"how-to/w3-route-fragment-path.md": "path /<name>#x/root/.ssh/id_rsa is outside",
		"how-to/w3-route-glued.md":         "path /<seg> is outside",
		"how-to/w3-route-double-open.md":   "path /<seg> is outside",
		"how-to/w3-route-escape-close.md":  "path /<seg> is outside",
		"how-to/w3-route-escape-open.md":   "path /<seg> is outside",
		// W2: an "@" after the masked user information.
		"how-to/userinfo-mask-later-at.md":    "user information in a URL",
		"how-to/userinfo-mask-at-password.md": "user information in a URL",
		// Paths behind more than one "/", dots glued to a placeholder, and
		// an encoded dot segment.
		"how-to/path-double-slash.md":          "path /tmp/x is outside",
		"how-to/path-placeholder-scheme.md":    "path /tmp/x is outside",
		"how-to/path-placeholder-dot.md":       "path /tmp/x is outside",
		"how-to/path-file-url-four-slashes.md": "path /etc/shadow is outside",
		"how-to/path-encoded-dotdot.md":        "holds a . or .. segment",
		// A key's value that is no secret, with more after it.
		"how-to/key-subst-echo-tab.md":     "the key password",
		"how-to/key-comma-word.md":         "the key password",
		"how-to/key-mask-comma-word.md":    "the key secret",
		"how-to/key-empty-quotes-glued.md": "the key password",
		"how-to/key-plain-quote-glued.md":  "the key password",
		"how-to/key-brace-word.md":         "the key password",
		"how-to/key-empty-comma-glued.md":  "the key password",
		"how-to/key-quote-reopened.md":     "the key password",
		// A quote that opens again after the one that closes the value,
		// echo behind a glued word, and an option inside a quoted command.
		"how-to/w1-flag-quote-next-string.md": "a secret= value",
		"how-to/w1-flag-json-next.md":         "a secrets= value",
		"how-to/pair-quote-reopened.md":       "a token= value",
		"how-to/subst-echo-glued.md":          "a password= value",
		"how-to/option-value-in-quotes.md":    "a token value after its option",
		// The final round. A secret option that directly follows another
		// option, and the two key options that take a secret.
		"how-to/option-after-long-flag.md":       "a password value after its option",
		"how-to/option-after-short-flag.md":      "a password value after its option",
		"how-to/option-after-flag-user.md":       "a password value after its option",
		"how-to/option-after-flag-login.md":      "a password value after its option",
		"how-to/option-after-flag-token.md":      "a token value after its option",
		"how-to/option-after-flag-passphrase.md": "a passphrase value after its option",
		"how-to/option-after-flag-quoted.md":     "a password value after its option",
		"how-to/option-after-secret-option.md":   "a password value after its option",
		"how-to/option-api-key.md":               "a api-key value after its option",
		"how-to/option-stream-key.md":            "a stream-key value after its option",
		// A secret key that is the first key of a nested flow collection,
		// with no white space after the bracket.
		"how-to/key-nested-json-outputs.md":  "the key srt_passphrase",
		"how-to/key-nested-json-sessions.md": "the key token_secret",
		"how-to/key-nested-json-second.md":   "the key token_secret",
		"how-to/key-nested-json-list.md":     "the key srt_passphrase",
		"how-to/key-nested-json-targets.md":  "the key secret",
		"how-to/key-nested-json-spaced.md":   "the key srt_passphrase",
		"how-to/key-nested-curl-body.md":     "the key srt_passphrase",
		"how-to/key-nested-flow-mapping.md":  "the key secret",
		"how-to/key-nested-flow-list.md":     "the key secret",
		"how-to/key-nested-flow-outputs.md":  "the key srt_passphrase",
		"how-to/key-nested-flow-sessions.md": "the key token_secret",
		"how-to/key-nested-flow-users.md":    "the key password",
		// A quoted value that opens "$(" and then a mark: no command.
		"how-to/key-subst-comma.md":   "the key password",
		"how-to/key-subst-hash.md":    "the key password",
		"how-to/key-subst-quote.md":   "the key password",
		"how-to/key-subst-brace.md":   "the key password",
		"how-to/key-subst-bracket.md": "the key password",
	})
}

// valueContexts are the places a text may stand in on a page, as the value
// rules tell them apart: prose, a code span, and a fence of each kind that
// the rules read alike.
var valueContexts = []string{"prose", "span", "sh", "text", "yaml other", "json"}

// codeContexts are valueContexts without prose: where a YAML or JSON key is
// read.
var codeContexts = valueContexts[1:]

// inContext returns a page that holds text in the context ctx, and whether
// the context can hold it: a code span holds no text with a backtick.
func inContext(t *testing.T, ctx, text string) (page, bool) {
	t.Helper()
	body := "```" + ctx + "\n" + text + "\n```\n"
	switch ctx {
	case "prose":
		body = text + "\n"
	case "span":
		if strings.Contains(text, "`") {
			return page{}, false
		}
		body = "It is `" + text + "` here.\n"
	}
	p, err := parsePage("how-to/x.md", []byte("---\ntitle: A fixture\ndescription: A fixture page of the docs lint.\ntype: how-to\n---\n\n"+body))
	if err != nil {
		t.Fatal(err)
	}
	return p, true
}

// TestValueFormsInEveryContext holds the final round's forms to each
// context, which a fixture page shows in one only: a secret option after
// another option and a secret key that opens a nested flow collection fail
// wherever they stand, their nearest forms without a secret pass there, and
// so does each text that the widenings' fix rounds refused by mistake.
func TestValueFormsInEveryContext(t *testing.T) {
	check := func(text string, contexts []string, want bool) {
		t.Helper()
		for _, ctx := range contexts {
			p, ok := inContext(t, ctx, text)
			if !ok {
				continue
			}
			if probs := exampleValues(p); (len(probs) == 0) != want {
				t.Errorf("%q in %s: passes = %v, want %v; problems %v", text, ctx, len(probs) == 0, want, probs)
			}
		}
	}
	prose := valueContexts[:1]
	for _, c := range []struct {
		name     string
		contexts []string
		pass     bool
		texts    []string
	}{
		{"a secret option after another option", valueContexts, false, []string{
			`tool --verbose --password hunter2`,
			`tool -v --password hunter2`,
			`mysql -v --password hunter2 -u ops`,
			`docker login -q --password hunter2`,
			`tool --rm --token abcdef123`,
			`ffmpeg -y -passphrase hunter22abc -i x`,
			`tool --verbose --password "hunter2"`,
			`tool --token --password hunter2`,
			`tool --api-key abcdef123`,
			`tool --stream-key abcdef123`,
			`tool -v --api-key 'abcdef123'`,
			`tool -v --stream-key "abcdef123"`,
			// The forms the option rule read before.
			`tool --user ops --password hunter2`,
			`tool --password hunter2 --verbose`,
			`tool --api-key=abcdef123`,
			`openssl pkcs12 -in x.p12 -passin pass:hunter2 -nodes`,
			`ffmpeg -pass hunter2 -i a.mp4`,
		}},
		{"the nearest options without a secret", valueContexts, true, []string{
			`tool --verbose --password <password>`,
			`tool -v --password $PW`,
			`mysql -v --password <password> -u ops`,
			`docker login -q --password "$PW"`,
			`tool --rm --token $TOKEN`,
			`ffmpeg -y -passphrase <srt-passphrase> -i x`,
			`tool --verbose --password "<password>"`,
			`tool --token --password <password>`,
			`tool --api-key <token>`,
			`tool --stream-key $KEY`,
			`tool --verbose --secrets 1`,
			`tool --verbose --password-stdin`,
			`tool -v --token-ttl 60`,
			// A bare --key names a key file.
			`tool --key abcdef123`,
			`tool -v --key /etc/openstreamer/tls/key.pem`,
		}},
		{"a secret key that opens a nested flow collection", codeContexts, false, []string{
			`{"outputs":{"srt_passphrase":"realpassphrase1"}}`,
			`{"sessions":{"token_secret":"abcdefgh12345678"}}`,
			`{"name":"demo","sessions":{"token_secret":"abcdefgh12345678"}}`,
			`{"streams":[{"srt_passphrase":"realpassphrase1"}]}`,
			`{"targets":[{"secret":"realsecret1"}]}`,
			`{"outputs": {"srt_passphrase": "realpassphrase1"}}`,
			`curl -d '{"outputs":{"srt_passphrase":"realpassphrase1"}}' http://127.0.0.1:8081/api/v1/streams/demo`,
			`target: {secret: hunter2, name: ops}`,
			`targets: [{secret: hunter2}]`,
			`outputs: {srt_passphrase: realpassphrase1}`,
			`sessions: {token_secret: abcdefgh12345678}`,
			`users: [{password: hunter2, name: ops}]`,
			`a: {b: {c: {secret: hunter2}}}`,
			// The forms the key rule read before.
			`[{"secret":"realsecret1"}]`,
			`target: { secret: hunter2, name: ops }`,
			`users: [{name: ops, password: hunter2}]`,
			`{"webhooks":{"targets":[{"secret":"realsecret1"}]}}`,
			`[{"name":"a","secret":"xxxxx"},{"name":"b","secret":"realsecret1"}]`,
		}},
		{"the nearest nested keys without a secret", valueContexts, true, []string{
			`{"outputs":{"srt_passphrase":"xxxxx"}}`,
			`{"outputs":{"srt_passphrase":"<srt-passphrase>"}}`,
			`{"sessions":{"token_secret":"$SECRET"}}`,
			`{"name":"demo","sessions":{"token_secret":"<token-secret>"}}`,
			`{"streams":[{"srt_passphrase":"xxxxx"}]}`,
			`{"targets":[{"secret":"<hook-secret>"}]}`,
			`{"outputs": {"srt_passphrase": "xxxxx"}}`,
			`curl -d '{"outputs":{"srt_passphrase":"<srt-passphrase>"}}' http://127.0.0.1:8081/api/v1/streams/demo`,
			`target: {secret: xxxxx, name: ops}`,
			`targets: [{secret: <hook-secret>}]`,
			`outputs: {srt_passphrase: $PASSPHRASE}`,
			`sessions: {token_secret: ${SECRET}}`,
			`users: [{password: <password-hash>, name: ops}]`,
		}},
		{"a quoted substitution that opens with a mark", codeContexts, false, []string{
			`password: "$(,hunter2)"`,
			`password: "$(#hunter2)"`,
			`password: "$('hunter2')"`,
			`password: "$(}hunter2"`,
			`password: "$(]hunter2"`,
		}},
		{"a substitution with a redirect or a variable for its command", valueContexts, true, []string{
			`password: "$(</etc/openstreamer/admin.pw)"`,
			`password: "$($HASH_COMMAND)"`,
			`password: "$(cat /etc/openstreamer/admin.pw)"`,
		}},
		{"texts that hold no secret and no host path", valueContexts, true, []string{
			`[{"name":"a","secret":"xxxxx"},{"name":"b","secret":"xxxxx"}]`,
			`{"targets":[{"url":"https://example.net/hook","secret":"xxxxx"},{"file":"events.jsonl"}]}`,
			`{"password":null},{"x":1}`,
			`curl 'http://127.0.0.1:8080/live/demo/index.m3u8?token='"$TOKEN"`,
			`openssl pkcs12 -in x.p12 -passin pass:<password> -nodes`,
			`sort --key=2 file`,
			`ffmpeg -pass 2 -i a.mp4`,
			`x --hash=sha256:<sha256>`,
			`x --token-ttl=60`,
			`x --token-id=s1`,
			`x -max-token-ttl-sec=60`,
			"Add **`?token=<token>`** to it.",
			`curl -H 'Accept: */*' http://127.0.0.1:8081/api/v1/me`,
			`-h/--help`,
			`-v/--verbose`,
			`(HLS)/(DASH)`,
			`**HLS**/DASH`,
			`$(pwd)/openstreamer.yaml`,
			`$ref: '#/components/schemas/Stream'`,
			`50%/50%`,
			`TOKEN=$T;export TOKEN`,
			`+/-`,
			`**/etc**`,
			`*/etc*`,
			`_/etc_`,
			`**/etc/openstreamer**`,
			`*/metrics*`,
			`80%/90%`,
			`[a](x.md)/[b](y.md)`,
			`**a**/**b**`,
		}},
		{"texts of a sentence, which pass in prose", prose, true, []string{
			`Use --token to pass it.`,
			"See [`?token=<token>`](x.md).",
			`[token=<token>](x.md)`,
			`See [token=<token>](x.md).`,
			`the home/landing page`,
			`Users/roles are listed`,
			`the root/admin user`,
		}},
		{"the nearest texts with a secret or a host path", valueContexts, false, []string{
			`curl 'http://127.0.0.1:8080/live/demo/index.m3u8?token='"hunter2"`,
			`curl 'http://127.0.0.1:8080/live/demo/index.m3u8?token='"$TOKEN"hunter2`,
			`sort --key=hunter2 file`,
			`x --hash=sha256:abcdef123`,
			`x --token=60`,
			`curl -H 'Accept: */*' /tmp/x`,
			`-o/tmp/x`,
			`(/etc)/shadow`,
			`**HLS**/tmp/x`,
			`$(pwd)/tmp/x`,
			`$(echo /etc)/shadow`,
			`$ref: '#/tmp/x'`,
			`50%/tmp/x`,
			`TOKEN=$T;export TOKEN=hunter2`,
			`TOKEN=<token>;hunter2`,
			`*/tmp/x*`,
			`_/tmp/x_`,
			`cat home/alice/x`,
		}},
		{"a value glued to a link, and a flag as a link's text", prose, false, []string{
			`[token=<token>](x.md)hunter2`,
			`[token=hunter2](x.md)`,
			`[secret=1](x.md)`,
		}},
		{"a home directory of one name, outside prose", codeContexts, false, []string{
			`cat home/alice`,
			`Users/alice`,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, text := range c.texts {
				check(text, c.contexts, c.pass)
			}
		})
	}
}

// TestPathStopsStartPaths holds the path rule to what closes W4's hole: a
// path may start after every byte that ends one, so the text after a path
// that passes is judged too.
func TestPathStopsStartPaths(t *testing.T) {
	for _, stop := range pathStops {
		before := "/etc" + string(stop)
		if pathInside(before) {
			t.Errorf("a path ends at %q, and no path starts after it", stop)
		}
		got := pathProblems(before+"/shadow", false)
		if !slices.ContainsFunc(got, func(m string) bool { return strings.Contains(m, "path /shadow is outside") }) {
			t.Errorf("after /etc and %q the path /shadow is not judged; got %v", stop, got)
		}
	}
}

// --- The secret placeholders (TestSecretPlaceholdersRefused) ---

func TestSecretPlaceholdersRefused(t *testing.T) {
	base := string(readFixture(t, "base.yaml"))
	noStreams := strings.Replace(base, "streams: []\n", "", 1)
	opt := configOptions()
	for _, c := range []struct {
		key, text, field string
	}{
		{"<password-hash>", base, "users[0].password"},
		{"<token-secret>", base, "sessions.token_secret"},
		{
			"<hook-secret>",
			base + "webhooks:\n  targets:\n    - name: ops\n      url: https://example.net/hook\n      secret: <hook-secret>\n",
			"secret",
		},
		{
			"<srt-passphrase>",
			noStreams + "streams:\n  - name: demo\n    inputs:\n      - url: https://example.net/live/a.m3u8\n" +
				"    outputs:\n      srt: true\n      srt_passphrase: <srt-passphrase>\n",
			"srt_passphrase",
		},
	} {
		t.Run(c.key, func(t *testing.T) {
			// Only the placeholder under test stays as written.
			raw := strings.ReplaceAll(substitute(strings.ReplaceAll(c.text, c.key, "\x00")), "\x00", c.key)
			_, err := config.Parse([]byte(raw), opt)
			if err == nil || !strings.Contains(err.Error(), c.field) {
				t.Errorf("config.Parse with %s written at its key = %v, want an error naming %s", c.key, err, c.field)
			}
			if _, err := config.Parse([]byte(substitute(c.text)), opt); err != nil {
				t.Errorf("config.Parse with every placeholder filled in: %v", err)
			}
		})
	}
	// The named exception: a header value may be any visible text, so the
	// server accepts <header-value> as written (backlog: refuse a value that
	// is exactly a documented placeholder).
	text := noStreams +
		"streams:\n  - name: demo\n    inputs:\n      - url: https://example.net/live/a.m3u8\n        headers:\n          X-Key: <header-value>\n"
	text = strings.ReplaceAll(substitute(strings.ReplaceAll(text, "<header-value>", "\x00")), "\x00", "<header-value>")
	if _, err := config.Parse([]byte(text), opt); err != nil {
		t.Errorf("config.Parse with <header-value> at a header = %v, want it accepted (the named exception)", err)
	}
}

// --- The style guide's tables (TestPlaceholdersMatchStyleGuide) ---

// styleGuideTables compares the placeholder table and the example-values
// table of the style guide page p with the tests' own lists
// (placeholders, exampleValueKinds): the same placeholders, the same
// kinds, and the same values of each kind in the same order. A
// placeholder row whose third cell is only code spans gives the values
// substituted, in the order of its first cell's placeholders, and they
// must be the tests'.
func styleGuideTables(p page) []problem {
	var out []problem
	add := func(format string, a ...any) { out = append(out, problem{0, fmt.Sprintf(format, a...)}) }
	var got []string
	for _, r := range rows(p, "Placeholders") {
		if len(r) != 3 {
			add("placeholder row %q has %d cells, want 3", r, len(r))
			continue
		}
		keys := spans(r[0])
		got = append(got, keys...)
		if vals := spans(r[2]); strings.Trim(stripCode(r[2]), ", ") == "" && len(vals) == len(keys) {
			for i, k := range keys {
				if placeholders[k] != vals[i] {
					add("the style guide substitutes %q for %s, the tests %q", vals[i], k, placeholders[k])
				}
			}
		}
	}
	want := slices.Sorted(maps.Keys(placeholders))
	if slices.Sort(got); !slices.Equal(got, want) {
		add("the style guide's placeholders %q, the tests' %q", got, want)
	}
	kinds := exampleValueKinds()
	seen := map[string]bool{}
	for _, r := range rows(p, "Example values") {
		if len(r) < 2 {
			add("example-values row %q has too few cells", r)
			continue
		}
		want, ok := kinds[r[0]]
		if !ok {
			add("the example-values table has a kind %q the tests do not know", r[0])
			continue
		}
		seen[r[0]] = true
		if got := spans(r[1]); !slices.Equal(got, want) {
			add("example values %q: the style guide lists %q, the tests %q", r[0], got, want)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(kinds)) {
		if !seen[k] {
			add("the example-values table has no row %q", k)
		}
	}
	return out
}

func TestPlaceholdersMatchStyleGuide(t *testing.T) {
	p := pageAt(t, "contribute/style-guide.md")
	for _, pr := range styleGuideTables(p) {
		t.Errorf("%s: %s", p.path, pr.msg)
	}
	lintFixtures(t, "style-guide-tables", styleGuideTables, map[string]string{
		"contribute/missing-placeholder.md": `placeholders [`,
		"contribute/extra-placeholder.md":   `"<host>"`,
		"contribute/wrong-value.md":         `substitutes "admin" for <user>`,
		"contribute/short-row.md":           "has 2 cells, want 3",
		"contribute/unknown-kind.md":        `a kind "Servers"`,
		"contribute/missing-kind.md":        `no row "Hosts"`,
		"contribute/wrong-values.md":        `example values "Hosts"`,
	})
}

// --- Prose (TestStyleWords, TestSentenceLength) ---

// bannedRE matches R-DC4's banned words, whole words in any case.
var bannedRE = regexp.MustCompile(`(?i)\b(we|our|will|simply|just|easy|easily|obviously|of\s+course|please)\b`)

// wordLines are the prose lines of p with inline code, link destinations
// and autolinks removed, after the title and the description.
func wordLines(p page) []numbered {
	var out []numbered
	for _, k := range []string{"title", "description"} {
		if s, ok := p.front[k].(string); ok {
			out = append(out, numbered{1, s})
		}
	}
	for _, l := range proseLines(p) {
		l.text = autolinkIn.ReplaceAllString(linkDestRE.ReplaceAllString(l.text, "]"), "")
		out = append(out, l)
	}
	return out
}

// styleWords is TestStyleWords' rule, judged per prose unit (proseUnits),
// so that a phrase wrapped across lines is still seen. A generated page is
// skipped.
func styleWords(p page) []problem {
	if isGenerated(p) {
		return nil
	}
	var out []problem
	for _, l := range proseUnits(p) {
		for _, w := range bannedRE.FindAllString(l.text, -1) {
			out = append(out, problem{l.line, fmt.Sprintf("banned word %q", strings.ToLower(w))})
		}
	}
	return out
}

func TestStyleWords(t *testing.T) {
	lintSource(t, styleWords)
	lintFixtures(t, "style-words", styleWords, map[string]string{
		"how-to/we.md":          `banned word "we"`,
		"how-to/will.md":        `banned word "will"`,
		"how-to/our-heading.md": `banned word "our"`,
		"how-to/of-course.md":   `banned word "of course"`,
		"how-to/title.md":       `banned word "simply"`,
		"how-to/table.md":       `banned word "just"`,
	})
}

var (
	listItemRE = regexp.MustCompile(`^(?:[-*+]|[0-9]+[.)])\s+`)
	sentenceRE = regexp.MustCompile(`[.!?]+(?:\s+|$)`)
)

// proseUnits splits p's prose into the units judged on their own: a
// paragraph, a list item, a table cell, a heading.
func proseUnits(p page) []numbered {
	var out []numbered
	var cur *numbered
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}
	prev := -1
	for _, l := range wordLines(p) {
		if l.line != prev+1 || l.line == 1 {
			flush()
		}
		prev = l.line
		s := strings.TrimSpace(l.text)
		for strings.HasPrefix(s, ">") {
			s = strings.TrimSpace(s[1:])
		}
		switch {
		case s == "":
			flush()
		case strings.HasPrefix(s, "|"):
			flush()
			if !delimRE.MatchString(s) {
				for _, c := range cells(s) {
					out = append(out, numbered{l.line, c})
				}
			}
		case headingRE.MatchString(l.text):
			flush()
			out = append(out, numbered{l.line, strings.TrimLeft(s, "# ")})
		case listItemRE.MatchString(s):
			flush()
			cur = &numbered{l.line, listItemRE.ReplaceAllString(s, "")}
		case cur == nil:
			cur = &numbered{l.line, s}
		default:
			cur.text += " " + s
		}
	}
	flush()
	return out
}

// maxWords is R-DC4's sentence length.
const maxWords = 40

// sentenceLength is TestSentenceLength's rule. A generated page is skipped.
func sentenceLength(p page) []problem {
	if isGenerated(p) {
		return nil
	}
	var out []problem
	for _, u := range proseUnits(p) {
		for _, s := range sentenceRE.Split(u.text, -1) {
			n := 0
			for _, w := range strings.Fields(s) {
				if strings.ContainsFunc(w, func(r rune) bool { return isUpper(r) || isLower(r) || r >= '0' && r <= '9' }) {
					n++
				}
			}
			if n > maxWords {
				out = append(out, problem{u.line, fmt.Sprintf("a sentence of %d words, over %d", n, maxWords)})
			}
		}
	}
	return out
}

func TestSentenceLength(t *testing.T) {
	lintSource(t, sentenceLength)
	lintFixtures(t, "sentence-length", sentenceLength, map[string]string{
		"how-to/paragraph.md":  "a sentence of 41 words",
		"how-to/wrapped.md":    "a sentence of 41 words",
		"how-to/list-item.md":  "a sentence of 41 words",
		"how-to/table-cell.md": "a sentence of 41 words",
	})
}

// --- Page structure (TestPageStructure) ---

// structure is the "##" headings each page type needs (R-DC4).
var structure = map[string][]string{
	"tutorial": {"Objectives", "Before you begin", "Clean up", "What's next"},
	"how-to":   {"Before you begin", "Steps", "Check it worked"},
	"release":  {"Highlights", "Changes", "Upgrade guide"},
}

// tableRowProblem reports a table row of p at i that does not start with
// "|": a delimiter row, a header row above a delimiter row, or a row below
// a row that starts with "|".
func tableRowProblem(p page, in []int, i int) string {
	row := func(j int) string {
		if j < 0 || j >= len(p.lines) || in[j] != outside {
			return ""
		}
		return strings.TrimSpace(unquote(p.lines[j]))
	}
	l := row(i)
	if !strings.Contains(l, "|") || strings.HasPrefix(l, "|") {
		return ""
	}
	isDelim := func(r string) bool { return strings.Contains(r, "|") && delimRE.MatchString(r) }
	if isDelim(l) || isDelim(row(i+1)) || strings.HasPrefix(row(i-1), "|") {
		return "a table row must start with |"
	}
	return ""
}

var (
	closingHashRE = regexp.MustCompile(`^ {0,3}#{1,4}[ \t].*[ \t]#+[ \t]*$`)
	deepHeadingRE = regexp.MustCompile(`^ {0,3}#{5,}(\s|$)`)
	linkTargetRE  = regexp.MustCompile(`\]\(([^)\s]+)\)`)
)

// pageStructure is TestPageStructure's rule. On every page, the forms the
// scanner and pkg/markdown read alike: no heading deeper than "####", no
// heading closed by "#" signs, and every table row starting with "|". A
// generated page or a stub is skipped otherwise.
func pageStructure(p page) []problem {
	var out []problem
	_, in := scanFences(p)
	for i, l := range p.lines {
		if in[i] != outside {
			continue
		}
		if deepHeadingRE.MatchString(l) {
			out = append(out, problem{p.lineNo(i), "a heading deeper than ####"})
		}
		if closingHashRE.MatchString(l) {
			out = append(out, problem{p.lineNo(i), "a heading closed by # signs: leave them out"})
		}
		if msg := tableRowProblem(p, in, i); msg != "" {
			out = append(out, problem{p.lineNo(i), msg})
		}
	}
	if isGenerated(p) || isStub(p) {
		return out
	}
	typ, _ := p.front["type"].(string)
	var h2 []string
	for _, h := range headings(p) {
		if h.level == 2 {
			h2 = append(h2, h.text)
		}
	}
	for _, want := range structure[typ] {
		if !slices.Contains(h2, want) {
			out = append(out, problem{0, fmt.Sprintf("a %s needs a \"## %s\" heading", typ, want)})
		}
	}
	switch typ {
	case "concept":
		if slices.Contains(h2, "Steps") {
			out = append(out, problem{0, "a concept has no \"## Steps\" heading"})
		}
		if !linksReference(p) {
			out = append(out, problem{0, "a concept links at least one reference page"})
		}
	case "tutorial", "how-to":
		if !slices.ContainsFunc(fences(p), func(f fence) bool { return strings.Fields(f.info + " x")[0] == "sh" }) {
			out = append(out, problem{0, fmt.Sprintf("a %s needs at least one sh block", typ)})
		}
	}
	return out
}

// linksReference reports whether a prose link of p leads to a page of
// reference/.
func linksReference(p page) bool {
	for _, l := range proseLines(p) {
		for _, m := range linkTargetRE.FindAllStringSubmatch(l.text, -1) {
			dest, _, _ := strings.Cut(m[1], "#")
			if strings.HasSuffix(dest, ".md") && strings.HasPrefix(path.Join(pageDir(p), dest), "reference/") {
				return true
			}
		}
	}
	return false
}

func TestPageStructure(t *testing.T) {
	lintSource(t, pageStructure)
	lintFixtures(t, "structure", pageStructure, map[string]string{
		"how-to/no-check.md":                 `"## Check it worked"`,
		"how-to/no-sh.md":                    "at least one sh block",
		"tutorials/no-clean-up.md":           `"## Clean up"`,
		"concepts/steps.md":                  `no "## Steps"`,
		"concepts/no-reference.md":           "links at least one reference page",
		"releases/v2.0.0.md":                 `"## Upgrade guide"`,
		"reference/deep-heading.md":          "deeper than ####",
		"reference/generated-deep.md":        "deeper than ####",
		"reference/table-no-leading-pipe.md": "must start with |",
		"reference/table-header-no-pipe.md":  "must start with |",
		"reference/table-body-no-pipe.md":    "must start with |",
		"reference/heading-closing-hash.md":  "closed by # signs",
	})
}

// --- Examples the server reads (TestConfigExamplesValid, TestStreamExamplesValid) ---

// configOptions are the options the server parses its config file with
// (internal/server's New, C9), at docsIterations.
func configOptions() config.Options {
	return config.Options{RequiredIterations: docsIterations, Listens: ingest.Listens, ListenApp: ingest.ListenApp}
}

// checkConfig parses text as the server parses its config file: Parse,
// then CheckPaths with the config file in the install layout (C9).
func checkConfig(text []byte) error {
	parsed, err := config.Parse(text, configOptions())
	if err != nil {
		return err
	}
	return errors.Join(config.CheckPaths(parsed.Doc, docsConfigFile)...)
}

// overlay lays the top-level keys of fragment over those of base.
func overlay(base, fragment []byte) ([]byte, error) {
	var b, f yaml.Node
	if err := yaml.Unmarshal(base, &b); err != nil {
		return nil, fmt.Errorf("the base: %w", err)
	}
	if err := yaml.Unmarshal(fragment, &f); err != nil {
		return nil, err
	}
	if len(f.Content) != 1 || f.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("a yaml fragment holds top-level config keys")
	}
	top := b.Content[0]
	for i := 0; i+1 < len(f.Content[0].Content); i += 2 {
		k, v := f.Content[0].Content[i], f.Content[0].Content[i+1]
		j := slices.IndexFunc(top.Content, func(n *yaml.Node) bool { return n.Value == k.Value })
		if j >= 0 && j%2 == 0 {
			top.Content[j+1] = v
		} else {
			top.Content = append(top.Content, k, v)
		}
	}
	return yaml.Marshal(&b)
}

// configExamples returns TestConfigExamplesValid's rule over base.
func configExamples(base []byte) rule {
	return func(p page) []problem {
		var out []problem
		for _, f := range fences(p) {
			info := strings.Join(strings.Fields(f.info), " ")
			if info != "yaml config" && info != "yaml fragment" {
				continue
			}
			text := []byte(substitute(f.body))
			if info == "yaml fragment" {
				var err error
				if text, err = overlay(base, text); err != nil {
					out = append(out, problem{f.line, fmt.Sprintf("yaml fragment: %v", err)})
					continue
				}
			}
			if err := checkConfig(text); err != nil {
				out = append(out, problem{f.line, fmt.Sprintf("%s: the server refuses it: %v", info, err)})
			}
		}
		return out
	}
}

func TestConfigExamplesValid(t *testing.T) {
	base := []byte(substitute(string(readFixture(t, "base.yaml"))))
	if err := checkConfig(base); err != nil {
		t.Fatalf("testdata/base.yaml: %v", err)
	}
	r := configExamples(base)
	lintSource(t, r)
	lintFixtures(t, "config", r, map[string]string{
		"how-to/unknown-key.md":        "field colour not found",
		"how-to/no-editor.md":          "no editor",
		"how-to/fragment-unknown.md":   "unknown_stream",
		"how-to/fragment-list.md":      "holds top-level config keys",
		"how-to/paths-overlap.md":      "one contains the other",       // config.CheckPaths only
		"how-to/listen-in-template.md": "cannot hold a listen input",   // Options.Listens only
		"how-to/listen-app-overlap.md": "overlaps templates[0] (cams)", // Options.ListenApp only
	})
}

// streamTemplateMsg is the refusal of a stream block that names a
// template (R-DC4).
const streamTemplateMsg = "the stream names a template: write it as a yaml fragment with its template"

// checkStream lays the one stream of body, a YAML mapping or a JSON
// object, into base's streams and parses the result as the server parses
// its config file (checkConfig): the path a PUT of the stream takes, with
// config.Parse's strict decode.
func checkStream(base []byte, info, body string) error {
	dec := yaml.NewDecoder(strings.NewReader(body))
	var doc, extra yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return err
	}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("a %s block holds one stream", info)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("a %s block holds one stream", info)
	}
	stream := doc.Content[0]
	for i := 0; i+1 < len(stream.Content); i += 2 {
		if stream.Content[i].Value == "template" {
			return errors.New(streamTemplateMsg)
		}
	}
	frag, err := yaml.Marshal(map[string]any{"streams": []*yaml.Node{stream}})
	if err != nil {
		return err
	}
	text, err := overlay(base, frag)
	if err != nil {
		return err
	}
	return checkConfig(text)
}

// streamExamples returns TestStreamExamplesValid's rule over base.
func streamExamples(base []byte) rule {
	return func(p page) []problem {
		var out []problem
		for _, f := range fences(p) {
			info := strings.Join(strings.Fields(f.info), " ")
			if info != "yaml stream" && info != "json stream" {
				continue
			}
			if err := checkStream(base, info, substitute(f.body)); err != nil {
				out = append(out, problem{f.line, fmt.Sprintf("%s: %v", info, err)})
			}
		}
		return out
	}
}

func TestStreamExamplesValid(t *testing.T) {
	r := streamExamples([]byte(substitute(string(readFixture(t, "base.yaml")))))
	lintSource(t, r)
	lintFixtures(t, "streams", r, map[string]string{
		"how-to/template.md":      streamTemplateMsg,
		"how-to/json-template.md": streamTemplateMsg,
		"how-to/yaml-unknown.md":  "field colour not found",
		"how-to/json-unknown.md":  "field colour not found",
		"how-to/no-inputs.md":     "inputs: 0 inputs",
		"how-to/two-docs.md":      "holds one stream",
		"how-to/two-values.md":    "holds one stream",
	})
}
