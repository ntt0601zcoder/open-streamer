// Package apiref generates the API reference page of the documentation
// site, docs/reference/api.md, from the server's OpenAPI document
// (internal/api/openapi.json). The page is committed, and a test of package
// docs keeps it equal to what Markdown returns.
//
// The page is Markdown in the subset pkg/markdown renders. Every text the
// document supplies is escaped (escape, para) or put in a code span (code),
// so that it renders as written: a description can add no emphasis, link,
// tag, heading, list or table cell to the page.
package apiref

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// EditURL is the page's edit link: the file it is generated from, on
// GitHub. M7 moves it from the rebuild branch to main.
const EditURL = "https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/internal/api/openapi.json"

// apiPrefix is the path every route of the API proper starts with: such a
// route's group is its first segment after it.
const apiPrefix = "/api/v1/"

// methods are the operation keys of a path item, in the order the page
// lists a path's operations.
var methods = []string{"get", "head", "post", "put", "patch", "delete", "options", "trace"}

// document is what Markdown reads of an OpenAPI document.
type document struct {
	// Paths is each path's item: its operations by method, and maybe
	// "parameters", the item's own.
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Parameters map[string]parameter `json:"parameters"`
		Responses  map[string]response  `json:"responses"`
	} `json:"components"`
}

// operation is one operation of a path.
type operation struct {
	Summary     string `json:"summary"`
	Description string `json:"description"`
	// Role is x-role, the role the route needs; "" for an open route.
	Role string `json:"x-role"`
	// TokenRole is x-token-role: a user of the token role may call the
	// route too.
	TokenRole bool `json:"x-token-role"`
	// Security is nil when the operation has none of its own, and empty
	// for an open route.
	Security    *[]json.RawMessage  `json:"security"`
	Parameters  []parameter         `json:"parameters"`
	RequestBody *requestBody        `json:"requestBody"`
	Responses   map[string]response `json:"responses"`
}

// parameter is a parameter, or a reference to one of the components.
type parameter struct {
	Ref         string  `json:"$ref"`
	Name        string  `json:"name"`
	In          string  `json:"in"`
	Required    bool    `json:"required"`
	Description string  `json:"description"`
	Schema      *schema `json:"schema"`
}

func (p parameter) ref() string { return p.Ref }

// requestBody is an operation's request body.
type requestBody struct {
	Required    bool                 `json:"required"`
	Description string               `json:"description"`
	Content     map[string]mediaType `json:"content"`
}

// response is a response, or a reference to one of the components. A
// description beside a reference replaces the component's.
type response struct {
	Ref         string                     `json:"$ref"`
	Description string                     `json:"description"`
	Headers     map[string]json.RawMessage `json:"headers"`
	Content     map[string]mediaType       `json:"content"`
}

func (r response) ref() string { return r.Ref }

// mediaType is one content type of a body.
type mediaType struct {
	Schema *schema `json:"schema"`
}

// schema is what the page shows of a JSON schema.
type schema struct {
	Ref         string             `json:"$ref"`
	Type        typeList           `json:"type"`
	Format      string             `json:"format"`
	Const       json.RawMessage    `json:"const"`
	Enum        []json.RawMessage  `json:"enum"`
	Default     json.RawMessage    `json:"default"`
	Pattern     string             `json:"pattern"`
	Minimum     json.Number        `json:"minimum"`
	Maximum     json.Number        `json:"maximum"`
	MinLength   json.Number        `json:"minLength"`
	MaxLength   json.Number        `json:"maxLength"`
	Items       *schema            `json:"items"`
	Properties  map[string]*schema `json:"properties"`
	Required    []string           `json:"required"`
	Description string             `json:"description"`
	AllOf       []*schema          `json:"allOf"`
	OneOf       []*schema          `json:"oneOf"`
	AnyOf       []*schema          `json:"anyOf"`
}

// typeList is a schema's type: one name, or a list of them.
type typeList []string

// UnmarshalJSON reads a type name or a list of type names.
func (t *typeList) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*t = typeList{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*t = many
	return nil
}

// Markdown returns the Markdown of reference/api.md for the OpenAPI
// document openapi:
//
//   - the front matter: type reference, and edit set to EditURL, which
//     marks the page as generated;
//   - one "##" group per first path segment after /api/v1/, and one per
//     first segment of any other path (/healthz, /metrics), sorted;
//   - in each group, one "###" entry per operation, "METHOD path" as one
//     code span, sorted by path and then in the order of methods: the
//     role (x-role, x-token-role), the summary, the description, the
//     parameters, the request body and the responses, a reference to a
//     shared parameter or response replaced by what it names;
//   - the fixed "Profiling" group, the five /debug/pprof/ routes, which the
//     document does not hold;
//   - the fixed "Other paths on the API listeners" group.
//
// The same document gives the same bytes. Text taken from the document has
// its Markdown punctuation (\ ` * _ [ ] < > | #) escaped with a backslash,
// and what would open a list at the start of a paragraph too. An operation
// without x-role must be open (security: []), and a reference must name a
// component: anything else is an error, so that the page never states a
// role or a response the document does not.
func Markdown(openapi []byte) ([]byte, error) {
	var doc document
	if err := json.Unmarshal(openapi, &doc); err != nil {
		return nil, fmt.Errorf("apiref: parse the document: %w", err)
	}
	groups := map[string][]string{}
	for path := range doc.Paths {
		g := groupOf(path)
		groups[g] = append(groups[g], path)
	}
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	slices.Sort(names)

	p := &page{}
	p.add(frontMatter)
	p.add(intro...)
	for _, g := range names {
		p.add("## " + code(g))
		slices.Sort(groups[g])
		for _, path := range groups[g] {
			if err := doc.item(p, path); err != nil {
				return nil, err
			}
		}
	}
	p.add(profiling...)
	p.add(otherPaths...)
	return []byte(strings.Join(p.blocks, "\n\n") + "\n"), nil
}

// frontMatter is the page's front matter. The title, the description and
// the audience are those of the page in the site's tree (M6c's R-DC2).
const frontMatter = `---
title: API
description: Every route of the REST API.
type: reference
audience: [operators, developers]
edit: ` + EditURL + `
---`

// intro opens the page.
var intro = []string{
	"This page lists every route of the API listeners, `server.api.listen` and `server.api.tls_listen`. " +
		"It is generated from the server's OpenAPI document, which `GET /api/v1/openapi.json` serves. " +
		"The schemas that the tables name are in that document.",
	"[Use the API](../how-to/use-the-api.md) shows how to send credentials, make a write conditional and read an error.",
	"Each route names the role it needs. A viewer's route takes a viewer or an editor, and an editor's route takes an editor only. " +
		"A user of the token role may call only the routes that say so.",
}

// profiling is the fixed group of the pprof routes: the API registers them
// (api.Routes), and the OpenAPI document does not hold them.
var profiling = []string{
	"## Profiling",
	"These routes serve the profiles of Go's `net/http/pprof` package. The OpenAPI document does not hold them.",
	"### `GET /debug/pprof/`",
	"**Role:** editor",
	"The index of the profiles. A path below it that no other route of this group takes names one profile, " +
		"such as `/debug/pprof/heap` or `/debug/pprof/goroutine`.",
	"### `GET /debug/pprof/cmdline`",
	"**Role:** editor",
	"The command line of the running server, its arguments separated by NUL bytes.",
	"### `GET /debug/pprof/profile`",
	"**Role:** editor",
	"A CPU profile. The `seconds` query parameter sets how long it runs: 30 when absent.",
	"### `GET /debug/pprof/symbol`",
	"**Role:** editor",
	"Looks up the program counters that the query lists, and answers a table of program counters and function names.",
	"### `GET /debug/pprof/trace`",
	"**Role:** editor",
	"An execution trace. The `seconds` query parameter sets how long it runs: 1 when absent.",
}

// otherPaths is the fixed group of what the API listeners answer besides
// the API (internal/server's apiHandler).
var otherPaths = []string{
	"## Other paths on the API listeners",
	"The API listeners answer these paths too. They are no routes of the API: they take no credentials, " +
		"and the OpenAPI document does not hold them.",
	"| Path | What answers |\n|---|---|\n" +
		"| `/` | A redirect to `/console/`. |\n" +
		"| `/console/` | The console, a web page that calls this API. |\n" +
		"| `/docs/` | This documentation. |",
	"With `server.api.console` set to `false`, `/` and `/console/` answer as any path that no route has. " +
		"With `server.api.docs` set to `false`, `/docs/` does too.",
}

// page collects the blocks of the page: paragraphs, headings and tables,
// which a blank line separates.
type page struct{ blocks []string }

// add appends blocks, leaving out the empty ones.
func (p *page) add(blocks ...string) {
	for _, b := range blocks {
		if b != "" {
			p.blocks = append(p.blocks, b)
		}
	}
}

// table appends a table of the header and the rows, when it has rows.
func (p *page) table(header []string, rows [][]string) {
	if len(rows) == 0 {
		return
	}
	lines := make([]string, 0, len(rows)+2)
	lines = append(lines, row(header), "|"+strings.Repeat("---|", len(header)))
	for _, r := range rows {
		lines = append(lines, row(r))
	}
	p.add(strings.Join(lines, "\n"))
}

// row is one table row of the cells.
func row(cells []string) string { return "| " + strings.Join(cells, " | ") + " |" }

// groupOf is the group of a path: /api/v1/ and its first segment after
// that, or else its first segment alone.
func groupOf(path string) string {
	if rest, ok := strings.CutPrefix(path, apiPrefix); ok && rest != "" {
		seg, _, _ := strings.Cut(rest, "/")
		return apiPrefix + seg
	}
	seg, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	return "/" + seg
}

// item writes the entries of the path's operations.
func (d *document) item(p *page, path string) error {
	item := d.Paths[path]
	var shared []parameter
	if raw, ok := item["parameters"]; ok {
		if err := json.Unmarshal(raw, &shared); err != nil {
			return fmt.Errorf("apiref: %s: parse the parameters: %w", path, err)
		}
	}
	for _, m := range methods {
		raw, ok := item[m]
		if !ok {
			continue
		}
		name := strings.ToUpper(m) + " " + path
		var op operation
		if err := json.Unmarshal(raw, &op); err != nil {
			return fmt.Errorf("apiref: %s: parse the operation: %w", name, err)
		}
		if err := d.entry(p, name, op, shared); err != nil {
			return fmt.Errorf("apiref: %s: %w", name, err)
		}
	}
	return nil
}

// entry writes one operation's entry: name is "METHOD path", and shared
// are the parameters of its path item.
func (d *document) entry(p *page, name string, op operation, shared []parameter) error {
	p.add("### " + code(name))
	switch {
	case op.Role != "" && op.TokenRole:
		p.add("**Role:** " + escape(op.Role) + ". A user of the token role may call it too.")
	case op.Role != "":
		p.add("**Role:** " + escape(op.Role))
	case op.Security != nil && len(*op.Security) == 0:
		p.add("**Role:** none. The route takes no credentials.")
	default:
		return errors.New("no x-role, and security is not [] (an open route)")
	}
	p.add(para(op.Summary), para(op.Description))

	params, err := d.parameters(shared, op.Parameters)
	if err != nil {
		return err
	}
	if len(params) > 0 {
		rows := make([][]string, 0, len(params))
		for _, q := range params {
			rows = append(rows, []string{cell(code(q.Name)), escape(q.In), yesNo(q.Required), q.Schema.text(), escape(q.Description)})
		}
		p.add("**Parameters**")
		p.table([]string{"Name", "In", "Required", "Type", "Description"}, rows)
	}

	if b := op.RequestBody; b != nil {
		need := "optional"
		if b.Required {
			need = "required"
		}
		p.add("**Request body** ("+need+")", para(b.Description))
		types := sortedKeys(b.Content)
		rows := make([][]string, 0, len(types))
		for _, ct := range types {
			rows = append(rows, []string{cell(code(ct)), b.Content[ct].Schema.text()})
		}
		p.table([]string{"Content type", "Schema"}, rows)
		for _, ct := range types {
			p.properties("Properties of the "+code(ct)+" request body:", b.Content[ct].Schema)
		}
	}

	if len(op.Responses) == 0 {
		return errors.New("no response")
	}
	statuses := sortedKeys(op.Responses)
	rows := make([][]string, 0, len(statuses))
	resolved := make(map[string]response, len(statuses))
	for _, status := range statuses {
		r, err := d.response(status, op.Responses[status])
		if err != nil {
			return err
		}
		resolved[status] = r
		headers := sortedKeys(r.Headers)
		for i, h := range headers {
			headers[i] = cell(code(h))
		}
		rows = append(rows, []string{escape(status), escape(r.Description), strings.Join(headers, ", "), bodies(r.Content)})
	}
	p.add("**Responses**")
	p.table([]string{"Status", "Meaning", "Headers", "Body"}, rows)
	for _, status := range statuses {
		r := resolved[status]
		for _, ct := range sortedKeys(r.Content) {
			p.properties("Properties of the "+escape(status)+" "+code(ct)+" body:", r.Content[ct].Schema)
		}
	}
	return nil
}

// parameters returns an operation's parameters, each reference replaced by
// its component: the path item's first, then the operation's own, one of
// which replaces the path item's of the same name and place.
func (d *document) parameters(shared, own []parameter) ([]parameter, error) {
	var out []parameter
	for i, q := range slices.Concat(shared, own) {
		if q.Ref != "" {
			c, err := lookup("parameters", q.Ref, d.Components.Parameters)
			if err != nil {
				return nil, fmt.Errorf("parameter %q: %w", q.Ref, err)
			}
			q = c
		}
		if q.Name == "" {
			return nil, errors.New("a parameter has no name")
		}
		same := func(o parameter) bool { return o.Name == q.Name && o.In == q.In }
		if at := slices.IndexFunc(out, same); at >= 0 && i >= len(shared) {
			out[at] = q
			continue
		}
		out = append(out, q)
	}
	return out, nil
}

// response returns the response of a status, a reference replaced by its
// component: a description beside the reference is kept.
func (d *document) response(status string, r response) (response, error) {
	if r.Ref == "" {
		return r, nil
	}
	c, err := lookup("responses", r.Ref, d.Components.Responses)
	if err != nil {
		return response{}, fmt.Errorf("response %s %q: %w", status, r.Ref, err)
	}
	if r.Description != "" {
		c.Description = r.Description
	}
	return c, nil
}

// lookup returns the component of the kind (parameters, responses) that
// ref names. A reference into another kind or another document, to a name
// the components do not have, or to a component that is itself a
// reference, is an error.
func lookup[T interface{ ref() string }](kind, ref string, set map[string]T) (T, error) {
	var zero T
	prefix := "#/components/" + kind + "/"
	name, ok := strings.CutPrefix(ref, prefix)
	if !ok {
		return zero, fmt.Errorf("not a %s reference", prefix)
	}
	c, ok := set[name]
	switch {
	case !ok:
		return zero, errors.New("no such component")
	case c.ref() != "":
		return zero, errors.New("a reference to a reference")
	}
	return c, nil
}

// bodies is the Body cell of a response: its content types, those of one
// schema together, each with what the schema is.
func bodies(content map[string]mediaType) string {
	var order []string
	types := map[string][]string{}
	for _, ct := range sortedKeys(content) {
		s := content[ct].Schema.text()
		if _, ok := types[s]; !ok {
			order = append(order, s)
		}
		types[s] = append(types[s], cell(code(ct)))
	}
	parts := make([]string, 0, len(order))
	for _, s := range order {
		parts = append(parts, strings.Join(types[s], ", ")+": "+s)
	}
	return strings.Join(parts, "; ")
}

// properties appends the table of a body's properties under the label,
// when the body's schema is an object written in place.
func (p *page) properties(label string, s *schema) {
	if s == nil || s.Ref != "" || len(s.Properties) == 0 {
		return
	}
	names := sortedKeys(s.Properties)
	rows := make([][]string, 0, len(names))
	for _, n := range names {
		prop := s.Properties[n]
		desc := ""
		if prop != nil {
			desc = prop.Description
		}
		rows = append(rows, []string{cell(code(n)), prop.text(), yesNo(slices.Contains(s.Required, n)), escape(desc)})
	}
	p.add(label)
	p.table([]string{"Property", "Type", "Required", "Description"}, rows)
}

// text is what a table cell says of the schema: a named schema as its name
// in a code span, or else the type and its limits. It is safe in a cell.
func (s *schema) text() string {
	if s == nil {
		return "any"
	}
	if s.Ref != "" {
		return cell(code(strings.TrimPrefix(s.Ref, "#/components/schemas/")))
	}
	var out string
	switch {
	case len(s.AllOf) > 0:
		out = joinSchemas(s.AllOf, " and ")
	case len(s.OneOf) > 0:
		out = joinSchemas(s.OneOf, " or ")
	case len(s.AnyOf) > 0:
		out = joinSchemas(s.AnyOf, " or ")
	default:
		out = s.types()
	}
	if s.Format != "" {
		out += " (" + escape(s.Format) + ")"
	}
	var limits []string
	if len(s.Const) > 0 {
		limits = append(limits, "always "+value(s.Const))
	}
	if len(s.Enum) > 0 {
		vals := make([]string, 0, len(s.Enum))
		for _, v := range s.Enum {
			vals = append(vals, value(v))
		}
		limits = append(limits, "one of "+strings.Join(vals, ", "))
	}
	if s.Pattern != "" {
		limits = append(limits, "pattern "+cell(code(s.Pattern)))
	}
	if r := bounds(s.Minimum, s.Maximum); r != "" {
		limits = append(limits, r)
	}
	if r := bounds(s.MinLength, s.MaxLength); r != "" {
		limits = append(limits, "length "+r)
	}
	if len(s.Default) > 0 {
		limits = append(limits, "default "+value(s.Default))
	}
	return strings.Join(append([]string{out}, limits...), ", ")
}

// types is the schema's type names: an array with what it holds, and
// array or object for a schema that names no type but has items or
// properties.
func (s *schema) types() string {
	names := []string(s.Type)
	switch {
	case len(names) > 0:
	case s.Items != nil:
		names = []string{"array"}
	case len(s.Properties) > 0:
		names = []string{"object"}
	default:
		return "any"
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		if n == "array" && s.Items != nil {
			out = append(out, "array of "+s.Items.text())
			continue
		}
		out = append(out, escape(n))
	}
	return strings.Join(out, " or ")
}

// joinSchemas is the texts of the schemas, joined by sep.
func joinSchemas(list []*schema, sep string) string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, s.text())
	}
	return strings.Join(out, sep)
}

// bounds is a range of two limits, either of which may be absent.
func bounds(low, high json.Number) string {
	switch {
	case low != "" && high != "":
		return escape(low.String()) + " to " + escape(high.String())
	case low != "":
		return "at least " + escape(low.String())
	case high != "":
		return "at most " + escape(high.String())
	}
	return ""
}

// value is a JSON value in a code span, safe in a cell: a string as its
// text ("" as two quotes), anything else as compact JSON.
func value(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			s = `""`
		}
		return cell(code(s))
	}
	// raw was decoded from the document, so it is valid JSON and Compact
	// cannot fail.
	var b bytes.Buffer
	_ = json.Compact(&b, raw)
	return cell(code(b.String()))
}

// yesNo is a table's word for a flag.
func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// sortedKeys returns the keys of m, sorted.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// punctuation is the Markdown punctuation escape puts a backslash before.
const punctuation = "\\`*_[]<>|#"

// escape returns s as Markdown that renders as the text s, on one line:
// each run of white space becomes one space, and each character of
// punctuation gets a backslash. The result is safe in a paragraph after
// its first character (para), in a heading and in a table cell.
func escape(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(punctuation, s[i]) >= 0 {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// para is escape for a paragraph of its own: what would open a list or a
// thematic break at the start of the line ("-", "+", "1." or "1)") is
// escaped too.
func para(s string) string {
	e := escape(s)
	if e == "" {
		return ""
	}
	if e[0] == '-' || e[0] == '+' {
		return `\` + e
	}
	i := 0
	for i < len(e) && e[i] >= '0' && e[i] <= '9' {
		i++
	}
	if i > 0 && i < len(e) && (e[i] == '.' || e[i] == ')') {
		return e[:i] + `\` + e[i:]
	}
	return e
}

// code returns s as a code span that shows s, a line ending as a space:
// the span's backtick run is longer than any in s, and s is padded with a
// space on each side when it starts or ends with a backtick, or has a
// space at both ends that the renderer would strip. An empty s is no span.
func code(s string) string {
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
	if s == "" {
		return ""
	}
	longest, run := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	if s[0] == '`' || s[len(s)-1] == '`' || s[0] == ' ' && s[len(s)-1] == ' ' && strings.Trim(s, " ") != "" {
		s = " " + s + " "
	}
	ticks := strings.Repeat("`", longest+1)
	return ticks + s + ticks
}

// cell makes a code span safe in a table cell, where a pipe ends the cell
// even inside code: each pipe gets the backslash that the table removes.
// Escaped text needs no such step: escape has written its pipes so.
func cell(span string) string { return strings.ReplaceAll(span, "|", `\|`) }
