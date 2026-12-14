package apiref

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/pkg/markdown"
)

// twoPaths is a document of two paths with one operation each: a viewer's
// read with a parameter, a response of its own and two shared ones, and
// the open route.
const twoPaths = `{
 "openapi": "3.1.0",
 "info": {"title": "T", "version": "1", "description": "Not on the page."},
 "paths": {
  "/api/v1/streams/{name}": {
   "get": {
    "summary": "One stream's document.",
    "description": "The raw record, as written.",
    "x-role": "viewer",
    "security": [{"basicAuth": []}],
    "parameters": [{"$ref": "#/components/parameters/name"}],
    "responses": {
     "404": {"$ref": "#/components/responses/NotFound"},
     "200": {
      "description": "The stream.",
      "headers": {"ETag": {"$ref": "#/components/headers/ETag"}},
      "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Stream"}}}
     },
     "400": {"$ref": "#/components/responses/BadRequest", "description": "bad_request: a query that holds the key secrets."}
    }
   }
  },
  "/healthz": {
   "get": {
    "summary": "Whether the server answers.",
    "security": [],
    "responses": {
     "200": {
      "description": "The server answers.",
      "content": {"application/json": {"schema": {
       "type": "object", "required": ["status"],
       "properties": {"status": {"type": "string", "const": "ok", "description": "Always ok."}}
      }}}
     }
    }
   }
  }
 },
 "components": {
  "parameters": {
   "name": {"name": "name", "in": "path", "required": true, "description": "The stream's name.",
    "schema": {"type": "string", "pattern": "^[a-z0-9][a-z0-9-]{0,62}$"}}
  },
  "responses": {
   "BadRequest": {"description": "bad_request: a body of the wrong shape.",
    "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Error"}}}},
   "NotFound": {"description": "not_found: no such stream.",
    "headers": {"Retry-After": {"schema": {"type": "integer"}}},
    "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Error"}}}}
  }
 }
}`

// headingRE is a heading line of the generated page.
var headingRE = regexp.MustCompile(`(?m)^(#{1,6}) (.+)$`)

// headingsOf returns the headings of md as "## text", a code span's
// backticks removed.
func headingsOf(md string) []string {
	found := headingRE.FindAllStringSubmatch(md, -1)
	out := make([]string, 0, len(found))
	for _, m := range found {
		out = append(out, m[1]+" "+strings.Trim(m[2], "`"))
	}
	return out
}

// section returns the text of md from the heading line to the next heading.
func section(t *testing.T, md, heading string) string {
	t.Helper()
	_, rest, ok := strings.Cut(md, "\n"+heading+"\n")
	require.True(t, ok, "no heading %q in:\n%s", heading, md)
	if i := strings.Index(rest, "\n#"); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

func generate(t *testing.T, doc string) string {
	t.Helper()
	md, err := Markdown([]byte(doc))
	require.NoError(t, err)
	return string(md)
}

// render renders md, the page without its front matter, and fails the test
// when pkg/markdown refuses it.
func render(t *testing.T, md string) *markdown.Doc {
	t.Helper()
	_, body, ok := strings.Cut(strings.TrimPrefix(md, "---\n"), "\n---\n")
	require.True(t, ok, "no front matter")
	doc, err := markdown.Render([]byte(body), markdown.Options{})
	require.NoError(t, err)
	return doc
}

func TestMarkdownOneEntryPerOperation(t *testing.T) {
	md := generate(t, twoPaths)

	front, _, ok := strings.Cut(strings.TrimPrefix(md, "---\n"), "\n---\n")
	require.True(t, ok, "the page opens with front matter")
	assert.Equal(t, []string{
		"title: API",
		"description: Every route of the REST API.",
		"type: reference",
		"audience: [operators, developers]",
		"edit: " + EditURL,
	}, strings.Split(front, "\n"))
	assert.Equal(t, "https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/internal/api/openapi.json", EditURL)
	assert.NotContains(t, md, "Not on the page.", "the document's own description is not copied")

	var ops []string
	for _, h := range headingsOf(md) {
		if strings.HasPrefix(h, "### ") && !strings.Contains(h, "/debug/pprof/") {
			ops = append(ops, h)
		}
	}
	assert.Equal(t, []string{"### GET /api/v1/streams/{name}", "### GET /healthz"}, ops, "one entry per operation")
	assert.Contains(t, md, "\n### `GET /api/v1/streams/{name}`\n", "an entry is one code span")

	get := section(t, md, "### `GET /api/v1/streams/{name}`")
	// The role, the summary and the description open the entry, in that
	// order.
	assert.True(t, strings.HasPrefix(get, "\n**Role:** viewer\n\nOne stream's document.\n\nThe raw record, as written.\n\n**Parameters**\n"), "the entry opens:\n%s", get)
	assert.Contains(t, get, "| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. |")
	assert.NotContains(t, get, "Request body")
	// A response of its own, with its header and body.
	assert.Contains(t, get, "| 200 | The stream. | `ETag` | `application/json`: `Stream` |")
	// A $ref response is expanded to the shared response's description,
	// headers and body.
	assert.Contains(t, get, "| 404 | not\\_found: no such stream. | `Retry-After` | `application/json`: `Error` |")
	// A description beside the $ref replaces the shared one.
	assert.Contains(t, get, "| 400 | bad\\_request: a query that holds the key secrets. |  | `application/json`: `Error` |")
	assert.NotContains(t, get, "a body of the wrong shape")
	assert.NotContains(t, get, "$ref")
	// The responses are sorted by status.
	i200, i400, i404 := strings.Index(get, "| 200 |"), strings.Index(get, "| 400 |"), strings.Index(get, "| 404 |")
	assert.True(t, i200 < i400 && i400 < i404, "statuses in order: %d %d %d", i200, i400, i404)

	health := section(t, md, "### `GET /healthz`")
	assert.Contains(t, health, "\n**Role:** none. The route takes no credentials.\n")
	assert.NotContains(t, health, "**Parameters**")
	assert.Contains(t, health, "| 200 | The server answers. |  | `application/json`: object |")
	assert.Contains(t, health, "\nProperties of the 200 `application/json` body:\n")
	assert.Contains(t, health, "| `status` | string, always `ok` | yes | Always ok. |")

	render(t, md)
}

func TestMarkdownDeterministic(t *testing.T) {
	first := generate(t, twoPaths)
	for range 20 {
		require.Equal(t, first, generate(t, twoPaths))
	}
	assert.True(t, strings.HasSuffix(first, "\n") && !strings.HasSuffix(first, "\n\n"), "one final newline")
	assert.NotContains(t, first, "\r")
	assert.NotContains(t, first, "\n\n\n", "no doubled blank line")
	for i, l := range strings.Split(first, "\n") {
		assert.Equal(t, strings.TrimRight(l, " \t"), l, "line %d has trailing space", i+1)
	}
}

// groupsDoc holds paths of several groups, written out of order.
const groupsDoc = `{"paths": {
 "/metrics": {"get": {"x-role": "viewer", "responses": {"200": {"description": "The metrics."}}}},
 "/api/v1/streams/{name}/dvr": {"get": {"x-role": "viewer", "responses": {"200": {"description": "The recording."}}}},
 "/api/v1/vod": {"get": {"x-role": "viewer", "responses": {"200": {"description": "The mounts."}}}},
 "/healthz": {"get": {"security": [], "responses": {"200": {"description": "Up."}}}},
 "/api/v1/streams": {
  "get": {"x-role": "viewer", "responses": {"200": {"description": "The streams."}}}
 },
 "/api/v1/streams/{name}": {
  "delete": {"x-role": "editor", "responses": {"204": {"description": "Gone."}}},
  "put": {"x-role": "editor", "responses": {"200": {"description": "Replaced."}}},
  "get": {"x-role": "viewer", "responses": {"200": {"description": "The stream."}}}
 },
 "/api/v1/streams/{name}/token": {
  "post": {"x-role": "editor", "x-token-role": true, "responses": {"200": {"description": "The token."}}}
 }
}}`

func TestMarkdownGroups(t *testing.T) {
	md := generate(t, groupsDoc)
	assert.Equal(t, []string{
		"## /api/v1/streams",
		"### GET /api/v1/streams",
		"### GET /api/v1/streams/{name}",
		"### PUT /api/v1/streams/{name}",
		"### DELETE /api/v1/streams/{name}",
		"### GET /api/v1/streams/{name}/dvr",
		"### POST /api/v1/streams/{name}/token",
		"## /api/v1/vod",
		"### GET /api/v1/vod",
		"## /healthz",
		"### GET /healthz",
		"## /metrics",
		"### GET /metrics",
		"## Profiling",
		"### GET /debug/pprof/",
		"### GET /debug/pprof/cmdline",
		"### GET /debug/pprof/profile",
		"### GET /debug/pprof/symbol",
		"### GET /debug/pprof/trace",
		"## Other paths on the API listeners",
	}, headingsOf(md))
	assert.Contains(t, md, "\n## `/api/v1/streams`\n", "a group's path is one code span")

	// The fixed groups, which the document does not hold.
	for _, p := range []string{"", "cmdline", "profile", "symbol", "trace"} {
		assert.Contains(t, section(t, md, "### `GET /debug/pprof/"+p+"`"), "\n**Role:** editor\n", p)
	}
	other := section(t, md, "## Other paths on the API listeners")
	var paths []string
	for _, l := range strings.Split(other, "\n") {
		if strings.HasPrefix(l, "| `") {
			paths = append(paths, strings.Trim(strings.Split(l, "|")[1], " `"))
		}
	}
	assert.Equal(t, []string{"/", "/console/", "/docs/"}, paths)

	token := section(t, md, "### `POST /api/v1/streams/{name}/token`")
	assert.Contains(t, token, "\n**Role:** editor. A user of the token role may call it too.\n")

	// An empty document still has the fixed groups.
	empty := headingsOf(generate(t, `{}`))
	assert.Equal(t, "## Profiling", empty[0])
	assert.Equal(t, "## Other paths on the API listeners", empty[len(empty)-1])
	assert.Len(t, empty, 7)

	// Every heading has an ID of its own.
	seen := map[string]bool{}
	for _, h := range render(t, md).Headings {
		assert.False(t, seen[h.ID], "heading ID %q twice", h.ID)
		seen[h.ID] = true
	}
	assert.True(t, seen["get-api-v1-streams-name"] && seen["api-v1-streams"] && seen["profiling"], "IDs: %v", seen)
}

func TestGroupOf(t *testing.T) {
	for path, want := range map[string]string{
		"/api/v1/streams":                  "/api/v1/streams",
		"/api/v1/streams/{name}/dvr":       "/api/v1/streams",
		"/api/v1/vod/{mount}/files/{path}": "/api/v1/vod",
		"/api/v1/openapi.json":             "/api/v1/openapi.json",
		"/healthz":                         "/healthz",
		"/metrics":                         "/metrics",
		"/other/deep/path":                 "/other",
		"/api/v1/":                         "/api",
		"/api/v2/streams":                  "/api",
		"/":                                "/",
		"no-slash":                         "/no-slash",
	} {
		assert.Equal(t, want, groupOf(path), path)
	}
}

// escapesDoc holds Markdown punctuation wherever the document's text goes:
// a summary, a description, a parameter's description, a request body's and
// a response's.
const escapesDoc = `{"paths": {"/api/v1/x": {"put": {
 "x-role": "editor",
 "summary": "1. a *b* <c> | d",
 "description": "- a *b* <c> | d\n\n# not a heading\twith [a link](https://example.net/) and ` + "`code`" + ` and a\\b_c_",
 "parameters": [
  {"name": "q|r", "in": "query", "description": "a *b* <c> | d",
   "schema": {"type": "string", "pattern": "^(a|b)` + "`" + `\\.$", "enum": ["", "x|y", "` + "`" + `"], "default": "x|y"}}
 ],
 "requestBody": {"description": "+ a *b* <c> | d", "content": {"text/x|y": {"schema": {"type": "string"}}}},
 "responses": {"200": {"description": "a *b* <c> | d"}}
}}}}`

func TestMarkdownEscapes(t *testing.T) {
	md := generate(t, escapesDoc)
	const escaped = `a \*b\* \<c\> \| d`
	assert.Contains(t, md, "\n1\\. "+escaped+"\n", "a summary that would open a list")
	assert.Contains(t, md, "\n\\- "+escaped+" \\# not a heading with \\[a link\\](https://example.net/) and \\`code\\` and a\\\\b\\_c\\_\n")
	assert.Contains(t, md, "\n\\+ "+escaped+"\n")
	assert.Contains(t, md, "| 200 | "+escaped+" |  |  |")

	doc := render(t, md)
	html := string(doc.HTML)
	const text = "a *b* &lt;c&gt; | d"
	for _, want := range []string{
		"<p>1. " + text + "</p>",
		"<p>- " + text + " # not a heading with [a link](https://example.net/) and `code` and a\\b_c_</p>",
		"<p>+ " + text + "</p>",
		"<td>" + text + "</td>",
	} {
		assert.Contains(t, html, want)
	}
	// The text of the document makes no markup of its own: no emphasis, no
	// link, no list, no heading beyond ours, no code but ours.
	for _, tag := range []string{"<em>", "<strong>a", `<a href="https://example.net`, "<ul>", "<ol>", "<h1", "<c>"} {
		assert.NotContains(t, html, tag)
	}
	for _, l := range doc.Links {
		assert.NotContains(t, l.Dest, "example.net", "the document's text makes no link")
	}
	assert.Equal(t, 1, strings.Count(html, "not a heading"))

	// A pipe never splits a cell: every row of a table has its header's
	// cells. In a cell, a code span's pipe is escaped for the table.
	assert.Contains(t, md, "| `q\\|r` | query | no | ")
	assert.Contains(t, html, "<td><code>q|r</code></td>")
	assert.Contains(t, html, "<code>^(a|b)`\\.$</code>", "a pattern with a backtick and a pipe")
	assert.Contains(t, html, `one of <code>&#34;&#34;</code>, <code>x|y</code>, <code>`+"`"+`</code>`)
	assert.Contains(t, html, "<td><code>text/x|y</code></td>")
	header := 0
	for i, l := range strings.Split(md, "\n") {
		if !strings.HasPrefix(l, "|") {
			header = 0
			continue
		}
		n := len(splitRow(l))
		if header == 0 {
			header = n
		}
		assert.Equal(t, header, n, "line %d: %s", i+1, l)
	}
}

// splitRow splits a table row as pkg/markdown does: on the pipes no
// backslash escapes, without the leading and the trailing one.
func splitRow(row string) []string {
	row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	var out []string
	last := 0
	for i := 0; i < len(row); i++ {
		switch {
		case row[i] == '\\' && i+1 < len(row) && row[i+1] == '|':
			i++
		case row[i] == '|':
			out = append(out, row[last:i])
			last = i + 1
		}
	}
	return append(out, row[last:])
}

func TestEscape(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"plain text.":            "plain text.",
		"\\ ` * _ [ ] < > | #":   "\\\\ \\` \\* \\_ \\[ \\] \\< \\> \\| \\#",
		"  a \n\t b  ":           "a b",
		"x{y}(z)!&-+=~.":         "x{y}(z)!&-+=~.",
		"<mount>://<path>":       `\<mount\>://\<path\>`,
		"W/\"…\"":                "W/\"…\"",
		"bad_request: a_b":       `bad\_request: a\_b`,
		"![img](x) <https://x/>": `!\[img\](x) \<https://x/\>`,
	} {
		assert.Equal(t, want, escape(in), in)
	}
	for in, want := range map[string]string{
		"- item":      `\- item`,
		"+ item":      `\+ item`,
		"--- ":        `\---`,
		"12. item":    `12\. item`,
		"3) item":     `3\) item`,
		"1.5 seconds": `1\.5 seconds`,
		"2026":        "2026",
		"-":           `\-`,
		"a - b":       "a - b",
		"":            "",
		"# h":         `\# h`,
	} {
		assert.Equal(t, want, para(in), in)
	}
}

func TestCode(t *testing.T) {
	for in, want := range map[string]string{
		"a":      "`a`",
		"a`b":    "``a`b``",
		"`a":     "`` `a ``",
		"a`":     "`` a` ``",
		"a``b`c": "```a``b`c```",
		" a ":    "`  a  `",
		"a|b":    "`a|b`",
		"a\nb":   "`a b`",
		"":       "",
		"  ":     "`  `",
	} {
		assert.Equal(t, want, code(in), "%q", in)
	}
	assert.Equal(t, "`a\\|b`", cell(code("a|b")))
	// What a code span holds is what the renderer shows.
	for _, in := range []string{"a`b", "`a", "a`", "a``b`c", " a ", "^[a-z]{0,62}$", "*"} {
		doc, err := markdown.Render([]byte(code(in)), markdown.Options{})
		require.NoError(t, err)
		want := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(in)
		assert.Equal(t, "<p><code>"+want+"</code></p>\n", string(doc.HTML), "%q", in)
	}
}

func TestSchemaText(t *testing.T) {
	for in, want := range map[string]string{
		`{"$ref": "#/components/schemas/Stream"}`:                                 "`Stream`",
		`{"$ref": "other.json#/x"}`:                                               "`other.json#/x`",
		`{"type": "string"}`:                                                      "string",
		`{"type": "string", "format": "binary"}`:                                  "string (binary)",
		`{"type": ["string", "null"]}`:                                            "string or null",
		`{"type": "string", "enum": ["hls", "dash"]}`:                             "string, one of `hls`, `dash`",
		`{"type": "string", "enum": ["*"]}`:                                       "string, one of `*`",
		`{"type": "string", "const": "ok"}`:                                       "string, always `ok`",
		`{"type": "boolean", "const": true}`:                                      "boolean, always `true`",
		`{"type": "string", "pattern": "^[0-9a-f]{32}$"}`:                         "string, pattern `^[0-9a-f]{32}$`",
		`{"type": "integer", "minimum": 1, "maximum": 10000, "default": 1000}`:    "integer, 1 to 10000, default `1000`",
		`{"type": "integer", "minimum": 0, "maximum": 253402300799}`:              "integer, 0 to 253402300799",
		`{"type": "integer", "minimum": 1}`:                                       "integer, at least 1",
		`{"type": "number", "maximum": 1.5}`:                                      "number, at most 1.5",
		`{"type": "string", "minLength": 1}`:                                      "string, length at least 1",
		`{"type": "string", "maxLength": 64}`:                                     "string, length at most 64",
		`{"type": "string", "minLength": 1, "maxLength": 64}`:                     "string, length 1 to 64",
		`{"type": "string", "default": "*"}`:                                      "string, default `*`",
		`{"type": "string", "default": ""}`:                                       "string, default `\"\"`",
		`{"type": "array", "items": {"$ref": "#/components/schemas/Asset"}}`:      "array of `Asset`",
		`{"type": "array", "items": {"type": "string"}}`:                          "array of string",
		`{"type": "array"}`:                                                       "array",
		`{"items": {"type": "integer"}}`:                                          "array of integer",
		`{"type": "object", "properties": {"a": {"type": "string"}}}`:             "object",
		`{"properties": {"a": {"type": "string"}}}`:                               "object",
		`{"allOf": [{"$ref": "#/components/schemas/A"}]}`:                         "`A`",
		`{"allOf": [{"$ref": "#/components/schemas/A"}, {"type": "object"}]}`:     "`A` and object",
		`{"oneOf": [{"$ref": "#/components/schemas/A"}, {"type": "null"}]}`:       "`A` or null",
		`{"anyOf": [{"type": "string"}, {"type": "integer"}], "default": [1, 2]}`: "string or integer, default `[1,2]`",
		`{}`:                                 "any",
		`{"description": "Only a comment."}`: "any",
	} {
		var s schema
		require.NoError(t, json.Unmarshal([]byte(in), &s), in)
		assert.Equal(t, want, s.text(), in)
	}
	assert.Equal(t, "any", (*schema)(nil).text())
}

// bodiesDoc has a request body with an inline object, several content types
// of one schema, a path item's own parameters and a parameter written in
// place.
const bodiesDoc = `{"paths": {"/api/v1/x/{id}": {
 "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}],
 "summary": "A path item's own text is not an operation.",
 "post": {
  "x-role": "editor",
  "parameters": [{"name": "limit", "in": "query", "description": "How many.", "schema": {"type": "integer", "minimum": 1}}],
  "requestBody": {
   "required": false,
   "description": "Optional: an empty body is the defaults.",
   "content": {"application/json": {"schema": {
    "type": "object",
    "required": ["id"],
    "properties": {
     "ttl_sec": {"type": "integer", "minimum": 0, "maximum": 86400, "description": "The lifetime."},
     "id": {"type": "string", "description": "An ID."},
     "action": {"type": "string", "enum": ["play", "publish"]}
    }
   }}}
  },
  "responses": {
   "200": {"description": "The bytes.", "content": {
    "video/mp4": {"schema": {"type": "string", "format": "binary"}},
    "video/mp2t": {"schema": {"type": "string", "format": "binary"}},
    "text/plain": {"schema": {"type": "string"}},
    "application/x-empty": {}
   }},
   "default": {"description": "Anything else."}
  }
 },
 "get": {
  "x-role": "viewer",
  "requestBody": {"required": true, "content": {"application/yaml": {"schema": {"type": "string", "maxLength": 4194304}}}},
  "responses": {"200": {"description": "Read."}}
 }
}}}`

func TestMarkdownBodies(t *testing.T) {
	md := generate(t, bodiesDoc)
	post := section(t, md, "### `POST /api/v1/x/{id}`")
	// The path item's parameters come first, then the operation's.
	assert.Contains(t, post, "| `id` | path | yes | string |  |\n| `limit` | query | no | integer, at least 1 | How many. |")
	assert.Contains(t, post, "\n**Request body** (optional)\n\nOptional: an empty body is the defaults.\n")
	assert.Contains(t, post, "| Content type | Schema |\n|---|---|\n| `application/json` | object |\n")
	assert.Contains(t, post, "\nProperties of the `application/json` request body:\n")
	// The properties are sorted by name, each name a code span of its own.
	assert.Contains(t, post, "| Property | Type | Required | Description |\n|---|---|---|---|\n"+
		"| `action` | string, one of `play`, `publish` | no |  |\n"+
		"| `id` | string | yes | An ID. |\n"+
		"| `ttl_sec` | integer, 0 to 86400 | no | The lifetime. |\n")
	// Content types of one schema share a line; the body's parts are sorted.
	assert.Contains(t, post, "| 200 | The bytes. |  | `application/x-empty`: any; `text/plain`: string; `video/mp2t`, `video/mp4`: string (binary) |")
	assert.Contains(t, post, "| 200 |")
	assert.Less(t, strings.Index(post, "| 200 |"), strings.Index(post, "| default | Anything else. |  |  |"))
	assert.NotContains(t, md, "A path item's own text")

	// A body with no content type has no table.
	del := section(t, generate(t, `{"paths": {"/api/v1/x": {"delete": {"x-role": "editor",
		"requestBody": {"description": "Nothing is read."}, "responses": {"204": {"description": "Gone."}}}}}}`), "### `DELETE /api/v1/x`")
	assert.Contains(t, del, "\n**Request body** (optional)\n\nNothing is read.\n\n**Responses**\n")

	// An operation's parameter replaces the path item's of the same name
	// and place, in its position; one of another place is added.
	over := section(t, generate(t, `{"paths": {"/api/v1/x/{id}": {
		"parameters": [
			{"name": "id", "in": "path", "required": true, "description": "The item's."},
			{"name": "limit", "in": "query", "description": "The item's."}],
		"get": {"x-role": "viewer",
			"parameters": [
				{"name": "limit", "in": "header", "description": "A header."},
				{"name": "id", "in": "path", "required": true, "description": "The operation's."}],
			"responses": {"200": {"description": "Read."}}}}}}`), "### `GET /api/v1/x/{id}`")
	assert.Contains(t, over, "| `id` | path | yes | any | The operation's. |\n"+
		"| `limit` | query | no | any | The item's. |\n"+
		"| `limit` | header | no | any | A header. |\n")
	assert.NotContains(t, over, "| `id` | path | yes | any | The item's. |")

	get := section(t, md, "### `GET /api/v1/x/{id}`")
	assert.Contains(t, get, "\n**Request body** (required)\n\n| Content type | Schema |\n|---|---|\n| `application/yaml` | string, length at most 4194304 |\n")
	assert.Less(t, strings.Index(md, "### `GET /api/v1/x/{id}`"), strings.Index(md, "### `POST /api/v1/x/{id}`"))
	render(t, md)
}

func TestMarkdownErrors(t *testing.T) {
	op := func(body string) string {
		return `{"paths": {"/api/v1/x": {"get": ` + body + `}}, "components": {
			"parameters": {"loop": {"$ref": "#/components/parameters/loop"}},
			"responses": {"Loop": {"$ref": "#/components/responses/Loop"}}}}`
	}
	for name, tc := range map[string]struct{ doc, want string }{
		"not JSON":              {`{`, "apiref: parse the document: "},
		"not an object":         {`[]`, "apiref: parse the document: "},
		"paths of another type": {`{"paths": []}`, "apiref: parse the document: "},
		"an operation of another type": {
			`{"paths": {"/api/v1/x": {"get": []}}}`, "apiref: GET /api/v1/x: parse the operation: ",
		},
		"a path item's parameters of another type": {
			`{"paths": {"/api/v1/x": {"parameters": {}}}}`, "apiref: /api/v1/x: parse the parameters: ",
		},
		"a schema's type of another kind": {
			op(`{"x-role": "viewer", "responses": {"200": {"description": "x", "content": {"text/plain": {"schema": {"type": 5}}}}}}`),
			"apiref: GET /api/v1/x: parse the operation: ",
		},
		"no role and not open": {
			op(`{"responses": {"200": {"description": "x"}}}`),
			"apiref: GET /api/v1/x: no x-role, and security is not [] (an open route)",
		},
		"no role and credentials": {
			op(`{"security": [{"basicAuth": []}], "responses": {"200": {"description": "x"}}}`),
			"apiref: GET /api/v1/x: no x-role, and security is not [] (an open route)",
		},
		"no response": {
			op(`{"x-role": "viewer"}`), "apiref: GET /api/v1/x: no response",
		},
		"a missing parameter": {
			op(`{"x-role": "viewer", "parameters": [{"$ref": "#/components/parameters/gone"}], "responses": {"200": {"description": "x"}}}`),
			`apiref: GET /api/v1/x: parameter "#/components/parameters/gone": no such component`,
		},
		"a parameter that refers to itself": {
			op(`{"x-role": "viewer", "parameters": [{"$ref": "#/components/parameters/loop"}], "responses": {"200": {"description": "x"}}}`),
			`apiref: GET /api/v1/x: parameter "#/components/parameters/loop": a reference to a reference`,
		},
		"a parameter of another document": {
			op(`{"x-role": "viewer", "parameters": [{"$ref": "other.json#/components/parameters/name"}], "responses": {"200": {"description": "x"}}}`),
			`apiref: GET /api/v1/x: parameter "other.json#/components/parameters/name": not a #/components/parameters/ reference`,
		},
		"a parameter with no name": {
			op(`{"x-role": "viewer", "parameters": [{"in": "query"}], "responses": {"200": {"description": "x"}}}`),
			"apiref: GET /api/v1/x: a parameter has no name",
		},
		"a missing response": {
			op(`{"x-role": "viewer", "responses": {"404": {"$ref": "#/components/responses/Gone"}}}`),
			`apiref: GET /api/v1/x: response 404 "#/components/responses/Gone": no such component`,
		},
		"a response that refers to itself": {
			op(`{"x-role": "viewer", "responses": {"404": {"$ref": "#/components/responses/Loop"}}}`),
			`apiref: GET /api/v1/x: response 404 "#/components/responses/Loop": a reference to a reference`,
		},
		"a response of another kind": {
			op(`{"x-role": "viewer", "responses": {"404": {"$ref": "#/components/schemas/Error"}}}`),
			`apiref: GET /api/v1/x: response 404 "#/components/schemas/Error": not a #/components/responses/ reference`,
		},
	} {
		md, err := Markdown([]byte(tc.doc))
		require.Error(t, err, name)
		assert.Nil(t, md, name)
		assert.Contains(t, err.Error(), tc.want, name)
	}
}

// TestMarkdownMethods: every operation key of a path item is an entry, in
// the fixed order, and no other key is.
func TestMarkdownMethods(t *testing.T) {
	written := []string{"trace", "options", "delete", "patch", "put", "post", "head", "get"}
	ops := make([]string, 0, len(written))
	for _, m := range written {
		ops = append(ops, `"`+m+`": {"x-role": "editor", "responses": {"200": {"description": "x"}}}`)
	}
	md := generate(t, `{"paths": {"/api/v1/x": {`+strings.Join(ops, ",")+`, "x-note": {"a": 1}, "servers": []}}}`)
	var got []string
	for _, h := range headingsOf(md) {
		if strings.HasSuffix(h, " /api/v1/x") && strings.HasPrefix(h, "### ") {
			got = append(got, strings.Fields(h)[1])
		}
	}
	assert.Equal(t, []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE"}, got)
}

// TestMarkdownHostileNames: a path, a status, a header's name and a
// property's name are the document's text too, and make no markup.
func TestMarkdownHostileNames(t *testing.T) {
	md := generate(t, `{"paths": {"/api/v1/a`+"`"+`b|c\n# d {#e}": {"get": {
		"x-role": "*viewer*",
		"responses": {"2|00 <b>": {
			"description": "x",
			"headers": {"X-`+"`"+`|H": {}},
			"content": {"application/json": {"schema": {"type": "object", "properties": {"p|`+"`"+`q": {"type": "<i>"}}}}}
		}}
	}}}}`)
	assert.Contains(t, md, "\n## ``/api/v1/a`b|c # d {#e}``\n")
	assert.Contains(t, md, "\n### ``GET /api/v1/a`b|c # d {#e}``\n")
	assert.Contains(t, md, "\n**Role:** \\*viewer\\*\n")
	assert.Contains(t, md, "| 2\\|00 \\<b\\> | x | ``X-`\\|H`` | `application/json`: object |")
	assert.Contains(t, md, "\nProperties of the 2\\|00 \\<b\\> `application/json` body:\n")
	assert.Contains(t, md, "| ``p\\|`q`` | \\<i\\> | no |  |")

	doc := render(t, md)
	html := string(doc.HTML)
	assert.Contains(t, html, "<code>GET /api/v1/a`b|c # d {#e}</code></h3>")
	assert.Contains(t, html, "<td>2|00 &lt;b&gt;</td>")
	assert.Contains(t, html, "<td><code>X-`|H</code></td>")
	assert.Contains(t, html, "<td><code>p|`q</code></td>\n<td>&lt;i&gt;</td>")
	assert.Contains(t, html, "<p><strong>Role:</strong> *viewer*</p>")
	// The headings are ours alone: the two of the hostile path, and the
	// fixed groups.
	assert.Len(t, doc.Headings, 2+7)
	for _, h := range doc.Headings {
		assert.NotEqual(t, "e", h.ID, "the path sets no heading ID")
	}
}
