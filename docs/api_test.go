package docs_test

// The API reference (M6c Task 5): reference/api.md is what apiref.Markdown
// makes of the server's OpenAPI document, and its entries are the API's
// routes, no more and no fewer.

import (
	"bytes"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/docs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/docsite/apiref"
)

// apiPage is the generated page, relative to docs/.
const apiPage = "reference/api.md"

// apiOtherPaths is the group of the paths on the API listeners that are no
// API routes: its headings are no entries.
const apiOtherPaths = "Other paths on the API listeners"

// TestAPIReferenceUpToDate: the committed page is the generator's output
// for the embedded document, byte for byte. After an edit of
// internal/api/openapi.json, generate the page again.
func TestAPIReferenceUpToDate(t *testing.T) {
	want, err := apiref.Markdown(api.OpenAPIDocument())
	if err != nil {
		t.Fatalf("apiref.Markdown: %v", err)
	}
	got, err := fs.ReadFile(docs.Source(), apiPage)
	if err != nil {
		t.Fatalf("%s: %v", apiPage, err)
	}
	if bytes.Equal(got, want) {
		return
	}
	gl, wl := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	line := 0
	for line < len(gl) && line < len(wl) && gl[line] == wl[line] {
		line++
	}
	at := func(l []string) string {
		if line < len(l) {
			return l[line]
		}
		return "(the end)"
	}
	t.Errorf("%s is not what apiref.Markdown makes of internal/api/openapi.json: generate it again.\nFirst difference at line %d:\n  page:      %q\n  generator: %q",
		apiPage, line+1, at(gl), at(wl))
}

// apiEntry is one "### METHOD path" entry of the page: the role its
// "**Role:**" line names, and whether that line admits the token role.
type apiEntry struct {
	role  string
	token bool
	line  int
}

// apiRoleRE is an entry's role line.
var apiRoleRE = regexp.MustCompile(`^\*\*Role:\*\* ([a-z]+)(.*)$`)

// apiEntries returns the entries of p by their heading text, "METHOD
// path": every "###" heading outside the apiOtherPaths group. A heading
// that appears twice, or an entry without a role line, is a problem.
func apiEntries(p page) (map[string]apiEntry, []string) {
	out := map[string]apiEntry{}
	var problems []string
	hs := headings(p)
	group := ""
	for i, h := range hs {
		if h.level <= 2 {
			group = h.text
		}
		if h.level != 3 || group == apiOtherPaths {
			continue
		}
		if first, ok := out[h.text]; ok {
			problems = append(problems, fmt.Sprintf("%s:%d: the entry %q appears twice (first at line %d)", p.path, h.line, h.text, first.line))
			continue
		}
		end := p.lineNo(len(p.lines))
		if i+1 < len(hs) {
			end = hs[i+1].line
		}
		e := apiEntry{line: h.line}
		for n := h.line + 1; n < end; n++ {
			if m := apiRoleRE.FindStringSubmatch(p.lines[n-p.first]); m != nil {
				e.role, e.token = m[1], strings.Contains(m[2], "token role")
				break
			}
		}
		if e.role == "" {
			problems = append(problems, fmt.Sprintf("%s:%d: the entry %q has no **Role:** line", p.path, h.line, h.text))
		}
		out[h.text] = e
	}
	return out, problems
}

// apiRouteKey is a route as the page's entries name it: the method and
// the path, a trailing wildcard {x...} read as {x} (the OpenAPI form).
func apiRouteKey(r api.Route) string {
	return r.Method + " " + strings.ReplaceAll(r.Path, "...}", "}")
}

// apiRouteProblems compares the routes with the entries of p as two sets:
// a route without an entry, an entry no route has (a stale one), and an
// entry whose role line is not the route's role and token flag.
func apiRouteProblems(routes []api.Route, p page) []string {
	got, problems := apiEntries(p)
	want := map[string]api.Route{}
	for _, r := range routes {
		want[apiRouteKey(r)] = r
	}
	for key, r := range want {
		e, ok := got[key]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: the route %q has no entry", p.path, key))
			continue
		}
		role := string(r.Role)
		if role == "" {
			role = "none"
		}
		if e.role != role || e.token != r.Token {
			problems = append(problems, fmt.Sprintf("%s:%d: the entry %q says role %q (token role: %t), the route has %q (%t)",
				p.path, e.line, key, e.role, e.token, role, r.Token))
		}
	}
	for key, e := range got {
		if _, ok := want[key]; !ok {
			problems = append(problems, fmt.Sprintf("%s:%d: the entry %q is stale: the API has no such route", p.path, e.line, key))
		}
	}
	sort.Strings(problems)
	return problems
}

// TestEveryRouteDocumented: the entries of reference/api.md are
// api.Routes(), as sets, each with its route's role.
func TestEveryRouteDocumented(t *testing.T) {
	routes := api.Routes()
	p := pageAt(t, apiPage)
	for _, msg := range apiRouteProblems(routes, p) {
		t.Error(msg)
	}
	if !isGenerated(p) {
		t.Errorf("%s: a generated page sets edit in its front matter", apiPage)
	}
	if got, _ := p.front["edit"].(string); got != apiref.EditURL {
		t.Errorf("%s: edit is %q, want %q", apiPage, got, apiref.EditURL)
	}
	keys := make([]string, 0, len(routes))
	for _, r := range routes {
		keys = append(keys, apiRouteKey(r))
	}
	// The wildcard route is read in its OpenAPI form.
	if !slices.Contains(keys, "GET /api/v1/vod/{mount}/files/{path}") {
		t.Errorf("the wildcard route is not read as {path}: %q", keys)
	}

	// The comparison fails both ways, on a page built for the purpose.
	fixture := func(body string) page {
		t.Helper()
		fp, err := parsePage(apiPage, []byte("---\ntitle: API\ndescription: A fixture.\ntype: reference\nedit: "+apiref.EditURL+"\n---\n\n"+body))
		if err != nil {
			t.Fatal(err)
		}
		return fp
	}
	two := []api.Route{
		{Method: "GET", Path: "/api/v1/vod/{mount}/files/{path...}", Role: "viewer"},
		{Method: "POST", Path: "/api/v1/streams/{name}/token", Role: "editor", Token: true},
		{Method: "GET", Path: "/healthz"},
	}
	const entries = "## `/api/v1/vod`\n\n### `GET /api/v1/vod/{mount}/files/{path}`\n\nA file.\n\n**Role:** viewer\n\n" +
		"## `/api/v1/streams`\n\n### `POST /api/v1/streams/{name}/token`\n\n**Role:** editor. A user of the token role may call it too.\n\n" +
		"## `/healthz`\n\n### `GET /healthz`\n\n**Role:** none. The route takes no credentials.\n\n"
	const other = "## " + apiOtherPaths + "\n\n### `GET /console/`\n\nNo entry.\n"
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"the same sets", entries + other, nil},
		{"a route without an entry", strings.Replace(entries, "### `GET /healthz`", "#### `GET /healthz`", 1) + other, []string{`the route "GET /healthz" has no entry`}},
		{"a stale entry", entries + "### `GET /api/v1/gone`\n\n**Role:** viewer\n\n" + other, []string{`the entry "GET /api/v1/gone" is stale`}},
		{"the wildcard form", strings.Replace(entries, "{path}`", "{path...}`", 1) + other, []string{
			`the entry "GET /api/v1/vod/{mount}/files/{path...}" is stale`, `the route "GET /api/v1/vod/{mount}/files/{path}" has no entry`,
		}},
		{"another role", strings.Replace(entries, "**Role:** viewer", "**Role:** editor", 1) + other, []string{`says role "editor" (token role: false), the route has "viewer" (false)`}},
		{"no token role", strings.Replace(entries, ". A user of the token role may call it too.", "", 1) + other, []string{`says role "editor" (token role: false), the route has "editor" (true)`}},
		{"an open route with a role", strings.Replace(entries, "**Role:** none. The route takes no credentials.", "**Role:** viewer", 1) + other, []string{`says role "viewer" (token role: false), the route has "none" (false)`}},
		{"no role line", strings.Replace(entries, "**Role:** viewer\n\n", "", 1) + other, []string{`has no **Role:** line`, `says role "" (token role: false)`}},
		{"an entry twice", entries + "### `GET /healthz`\n\n**Role:** none\n\n" + other, []string{`the entry "GET /healthz" appears twice `}},
		{"an entry under the other paths is none", entries + other + "\n### `GET /api/v1/late`\n\n**Role:** viewer\n", nil},
	} {
		got := apiRouteProblems(two, fixture(tc.body))
		if len(got) != len(tc.want) {
			t.Errorf("%s: problems %q, want %d holding %q", tc.name, got, len(tc.want), tc.want)
			continue
		}
		for _, w := range tc.want {
			if !slices.ContainsFunc(got, func(g string) bool { return strings.Contains(g, w) }) {
				t.Errorf("%s: no problem holding %q in %q", tc.name, w, got)
			}
		}
	}
}

// apiEscapeRE is a backslash escape of ASCII punctuation, as apiref writes
// before the Markdown punctuation of the document's text.
var apiEscapeRE = regexp.MustCompile(`\\([!-/:-@\[-` + "`" + `{-~])`)

// apiUnescaped returns p with the backslash escapes of its lines removed:
// the text as the reader sees it.
func apiUnescaped(p page) page {
	q := p
	q.lines = make([]string, len(p.lines))
	for i, l := range p.lines {
		q.lines[i] = apiEscapeRE.ReplaceAllString(l, "$1")
	}
	return q
}

// TestAPIReferenceUnescapedValues: apiref escapes the document's text, and
// an escape can split a name that the secret rule reads: of
// "token\_value=" it reads the name "value", which is no secret's. So the
// value rules read the generated page a second time, as it renders, beside
// TestExampleValues' reading of its source.
func TestAPIReferenceUnescapedValues(t *testing.T) {
	p := pageAt(t, apiPage)
	for _, pr := range exampleValues(apiUnescaped(p)) {
		t.Errorf("%s:%d (escapes removed): %s", p.path, pr.line, pr.msg)
	}

	// The second reading finds what an escape hides from the first.
	const hidden = "The pair token\\_value=opensesame is a secret, and so is \\<a\\> secret\\_code=opensesame."
	fp, err := parsePage(apiPage, []byte("---\ntitle: API\ndescription: A fixture.\ntype: reference\nedit: "+apiref.EditURL+"\n---\n\n"+hidden+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := exampleValues(fp); len(got) != 0 {
		t.Errorf("the escaped fixture is not hidden from the first reading: %v (the test needs another fixture)", got)
	}
	got := exampleValues(apiUnescaped(fp))
	for _, want := range []string{"a token_value= value", "a secret_code= value"} {
		if !slices.ContainsFunc(got, func(pr problem) bool { return strings.Contains(pr.msg, want) }) {
			t.Errorf("no problem holding %q in %v", want, got)
		}
	}
}
