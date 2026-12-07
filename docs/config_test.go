package docs_test

// The checks of the config reference, reference/config.md (M6c Task 6,
// R-DC3): its entries are exactly the keys of config.Document, each entry
// says its type, its default and how a change is applied, and the entries
// marked as secrets are exactly the keys config.Mask hides in the page's
// complete example.

import (
	"encoding"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/internal/config"
	"github.com/ntt0601zcoder/open-streamer/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/pkg/markdown"
)

// configPage is the config reference, relative to docs/.
const configPage = "reference/config.md"

// configSections are the top-level keys of the config file in the order
// configKeys walks them: config.Document's, with streams before templates,
// so that a type both share (spec.Input) is documented under streams
// (R-DC3's canonical place). TestConfigKeysWalk holds it equal to the
// document's own keys.
var configSections = []string{"version", "server", "users", "sessions", "vod", "webhooks", "dvr", "streams", "templates"}

// configApplies are the values an entry's "Applies" may hold (R-DC3, C22):
// restart is a key read at start only, reported in restart_required; live,
// outputs and rebuild are spec.Diff's three outcomes for a stream's key,
// and live is also a key outside streams that is applied without a
// restart.
var configApplies = []string{"restart", "live", "outputs", "rebuild"}

// configSecret is what an entry's "Secret" says: the only value.
const configSecret = "write-only"

// configKeys returns the config file's keys as dotted yaml paths without
// list markers ("streams.inputs.url"), walking config.Document by
// configKeysOf in the order of configSections.
func configKeys() []string {
	return configKeysOf(reflect.TypeFor[config.Document](), configSections)
}

// configKeysOf walks the struct type root by yaml tag and returns its
// leaves only (R-DC3): a scalar, a list of scalars, a map, or a named
// struct type met before at another path. A struct that is walked is never
// itself a key. A field's segment is its yaml tag's name; an untagged
// exported field is its lower-cased name (yaml.v3's rule), a tag "-" is
// skipped, and ",inline" descends without a segment. Pointers and slices
// are followed to their element. An anonymous struct is walked every time;
// a named one only the first time, and is a leaf afterwards, so the place
// it is documented at is its first. A type that reads itself from one
// scalar (yaml.Unmarshaler, encoding.TextUnmarshaler) is a scalar. order
// names root's fields in the order to walk them; one it does not name
// comes after those it does, in the struct's order.
func configKeysOf(root reflect.Type, order []string) []string {
	var out []string
	seen := map[reflect.Type]bool{root: true}
	var walk func(prefix string, t reflect.Type, order []string)
	walk = func(prefix string, t reflect.Type, order []string) {
		fields := make([]reflect.StructField, 0, t.NumField())
		for i := range t.NumField() {
			fields = append(fields, t.Field(i))
		}
		rank := func(f reflect.StructField) int {
			name, _, _ := configTag(f)
			if i := slices.Index(order, name); i >= 0 {
				return i
			}
			return len(order)
		}
		slices.SortStableFunc(fields, func(a, b reflect.StructField) int { return rank(a) - rank(b) })
		for _, f := range fields {
			name, inline, skip := configTag(f)
			if skip {
				continue
			}
			key := name
			if prefix != "" {
				key = prefix + "." + name
			}
			if inline {
				key = prefix
			}
			ft := f.Type
			for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array {
				ft = ft.Elem()
			}
			switch {
			case ft.Kind() != reflect.Struct || configScalar(ft):
				if inline {
					panic(fmt.Sprintf("configKeysOf: %s.%s is inline and no struct", t, f.Name))
				}
				out = append(out, key)
			case ft.Name() != "" && seen[ft]:
				out = append(out, key)
			default:
				if ft.Name() != "" {
					seen[ft] = true
				}
				walk(key, ft, nil)
			}
		}
	}
	walk("", root, order)
	return out
}

// configTag reads the yaml tag of f: its name, whether it is inline, and
// whether the field is no key at all (unexported, or tagged "-").
func configTag(f reflect.StructField) (name string, inline, skip bool) {
	if !f.IsExported() {
		return "", false, true
	}
	tag := f.Tag.Get("yaml")
	if tag == "-" {
		return "", false, true
	}
	name, flags, _ := strings.Cut(tag, ",")
	if name == "" {
		name = strings.ToLower(f.Name)
	}
	return name, slices.Contains(strings.Split(flags, ","), "inline"), false
}

// configScalar reports whether the struct type t is written as one scalar:
// it, or a pointer to it, reads itself from YAML or from text.
func configScalar(t reflect.Type) bool {
	for _, i := range []reflect.Type{reflect.TypeFor[yaml.Unmarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]()} {
		if t.Implements(i) || reflect.PointerTo(t).Implements(i) {
			return true
		}
	}
	return false
}

// configWalkLeaf and the types below are what TestConfigKeysWalk walks to
// pin each rule of configKeysOf.
type configWalkLeaf struct {
	URL  string `yaml:"url"`
	PIDs []int  `yaml:"pids,omitempty"`
}

type configWalkText struct{ v int }

func (c *configWalkText) UnmarshalText([]byte) error { c.v++; return nil }

type configWalkInline struct {
	Depth int `yaml:"depth"`
}

type configWalkRoot struct {
	Second []configWalkLeaf `yaml:"second"`
	First  []configWalkLeaf `yaml:"first,omitempty"`
	Block  struct {
		Listen string             `yaml:"listen"`
		Leaf   *configWalkLeaf    `yaml:"leaf"`
		Map    map[string]string  `yaml:"map"`
		Deep   [][]*string        `yaml:"deep"`
		Text   configWalkText     `yaml:"text"`
		Lists  [2]configWalkText  `yaml:"lists"`
		Nested struct{ On *bool } `yaml:"nested"`
	} `yaml:"block"`
	Untagged string
	Hidden   string           `yaml:"-"`
	Inline   configWalkInline `yaml:",inline"`
	private  string
}

func TestConfigKeysWalk(t *testing.T) {
	var root configWalkRoot
	root.private = "" // the walk skips it; the assignment keeps the field used
	got := configKeysOf(reflect.TypeOf(root), []string{"first", "second"})
	want := []string{
		// first is walked before second, whatever the struct's order, and
		// the named type both share is a leaf at its second place.
		"first.url", "first.pids", "second",
		// An anonymous struct is walked; a named type met before is a leaf
		// behind a pointer too; a map, a list of lists of scalars and a type
		// that reads itself from text are leaves.
		"block.listen", "block.leaf", "block.map", "block.deep", "block.text", "block.lists", "block.nested.on",
		// An untagged field is its lower-cased name, "-" is skipped, and an
		// inline struct adds no segment.
		"untagged", "depth",
	}
	if !slices.Equal(got, want) {
		t.Errorf("configKeysOf(configWalkRoot):\n%q\nwant:\n%q", got, want)
	}

	// The document's top-level keys are configSections, so the walk's order
	// names every section.
	doc := reflect.TypeFor[config.Document]()
	var top []string
	for i := range doc.NumField() {
		if name, _, skip := configTag(doc.Field(i)); !skip {
			top = append(top, name)
		}
	}
	slices.Sort(top)
	if sections := slices.Sorted(slices.Values(configSections)); !slices.Equal(top, sections) {
		t.Errorf("config.Document's top-level keys are %q, configSections %q", top, sections)
	}

	keys := configKeys()
	for _, k := range []string{
		"version", "server.api.cors.max_age_sec", "server.api.console", "streams.outputs.push.url",
		"streams.inputs.headers", "templates.inputs",
	} {
		if !slices.Contains(keys, k) {
			t.Errorf("configKeys() lacks %s", k)
		}
	}
	for _, k := range []string{"server", "server.api", "server.api.cors", "streams.outputs", "templates.inputs.url", "streams", "templates"} {
		if slices.Contains(keys, k) {
			t.Errorf("configKeys() holds %s, which is no leaf", k)
		}
	}
	if sorted := slices.Sorted(slices.Values(keys)); len(slices.Compact(sorted)) != len(keys) {
		t.Errorf("configKeys() repeats a key: %q", keys)
	}
	section := func(k string) string { s, _, _ := strings.Cut(k, "."); return s }
	if !slices.IsSortedFunc(keys, func(a, b string) int {
		return slices.Index(configSections, section(a)) - slices.Index(configSections, section(b))
	}) {
		t.Errorf("configKeys() is not in the order of configSections: %q", keys)
	}
	for _, k := range keys {
		if markdown.Slug(k) != k {
			t.Errorf("the key %s is not its own anchor: Slug gives %q", k, markdown.Slug(k))
		}
	}
}

func TestConfigKeysDocumented(t *testing.T) {
	p := pageAt(t, configPage)
	got := entries(t, p)
	want := configKeys()
	var missing, stale []string
	for _, k := range want {
		if _, ok := got[k]; !ok {
			missing = append(missing, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(got)) {
		if !slices.Contains(want, k) {
			stale = append(stale, fmt.Sprintf("%s (line %d)", k, got[k]))
		}
	}
	if len(missing) > 0 {
		t.Errorf("%s has no entry for %d keys of the config file:\n  %s", p.path, len(missing), strings.Join(missing, "\n  "))
	}
	if len(stale) > 0 {
		t.Errorf("%s has %d entries that are no key of the config file:\n  %s", p.path, len(stale), strings.Join(stale, "\n  "))
	}

	// One "##" per top-level section: an entry sits under the heading that
	// is its section's name as code, and a key of the top level itself
	// (version) under configTopHeading.
	under := heading{}
	for _, h := range headings(p) {
		switch {
		case h.level <= 2:
			under = h
		case h.level == 3 && h.code != "":
			section, _, nested := strings.Cut(h.code, ".")
			if want := "## `" + section + "`"; nested && under.code != section {
				t.Errorf("%s:%d: the entry %s is not under %q", p.path, h.line, h.code, want)
			} else if !nested && (under.code != "" || under.text != configTopHeading) {
				t.Errorf("%s:%d: the entry %s is not under \"## %s\"", p.path, h.line, h.code, configTopHeading)
			}
		}
	}
}

// configTopHeading is the "##" heading the keys of the file's top level
// are documented under.
const configTopHeading = "The file"

// configEntry is one entry of the config reference: the line of its
// heading, its fields ("Type", "Default", "Applies", "Secret") as written
// after the bold label, and its text outside fences.
type configEntry struct {
	line   int
	fields map[string]string
	text   string
}

// configFieldRE is a field line of an entry: "- **Type:** string", with or
// without the list marker.
var configFieldRE = regexp.MustCompile(`^(?:[-*] +)?\*\*([A-Za-z]+):\*\*[ \t]*(.*?)[ \t]*$`)

// configFields are the fields an entry may have.
var configFields = []string{"Type", "Default", "Applies", "Secret"}

// configEntries returns the entries of p by key, each with its fields and
// its text: the lines outside fences from its heading to the next heading
// of any level. A field written twice in one entry, or one that is not of
// configFields, fails the test.
func configEntries(t testing.TB, p page) map[string]configEntry {
	t.Helper()
	keys := entries(t, p)
	heads := map[int]heading{}
	for _, h := range headings(p) {
		heads[h.line] = h
	}
	_, in := scanFences(p)
	out := make(map[string]configEntry, len(keys))
	cur := ""
	for i, l := range p.lines {
		n := p.lineNo(i)
		if h, ok := heads[n]; ok {
			cur = ""
			if h.level == 3 && h.code != "" && keys[h.code] == n {
				cur = h.code
				out[cur] = configEntry{line: n, fields: map[string]string{}}
			}
			continue
		}
		if cur == "" || in[i] != outside {
			continue
		}
		e := out[cur]
		e.text += l + "\n"
		if m := configFieldRE.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			switch _, twice := e.fields[m[1]]; {
			case !slices.Contains(configFields, m[1]):
				t.Errorf("%s:%d: the entry %s has a field %q, want one of %q", p.path, n, cur, m[1], configFields)
			case twice:
				t.Errorf("%s:%d: the entry %s has %s twice", p.path, n, cur, m[1])
			default:
				e.fields[m[1]] = m[2]
			}
		}
		out[cur] = e
	}
	return out
}

// configSeeRE is the value of a canonical-place entry's field: "see" and a
// link to where the values are stated, as
// see [`streams.inputs`](#streams.inputs.url).
var configSeeRE = regexp.MustCompile("^see \\[`([^`]+)`\\]\\(#([^)\\s]+)\\)$")

// configSee reads a field's value as "see" and a link: name is the key or
// the block of keys the link's text names (streams.inputs, R-DC3's
// canonical place), and anchor the entry of this page it leads to.
func configSee(value string) (name, anchor string, ok bool) {
	m := configSeeRE.FindStringSubmatch(value)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// configEntryProblems returns what is wrong with the fields of the entry
// key, one text per problem (TestConfigEntriesComplete's rule). An entry
// has Type, Default and Applies. Either all three are "see" and one link:
// its text names another entry of the page, or the block that holds
// entries (streams.inputs), and its anchor is that entry or an entry of
// that block, which states its own values. Or Applies starts with a code
// span and every code span of it is one of configApplies (a key whose
// outcome depends on what else differs lists each). Secret, when there,
// says configSecret.
func configEntryProblems(all map[string]configEntry, key string) []string {
	e := all[key]
	var out []string
	for _, f := range []string{"Type", "Default", "Applies"} {
		if e.fields[f] == "" {
			out = append(out, fmt.Sprintf("has no **%s:**", f))
		}
	}
	if s, has := e.fields["Secret"]; has && s != configSecret {
		out = append(out, fmt.Sprintf("**Secret:** says %q, want %q", s, configSecret))
	}
	if len(out) > 0 {
		return out
	}
	var names, anchors []string
	for _, f := range []string{"Type", "Default", "Applies"} {
		v := e.fields[f]
		if name, anchor, ok := configSee(v); ok {
			names, anchors = append(names, name), append(anchors, anchor)
		} else if strings.HasPrefix(v, "see ") {
			out = append(out, fmt.Sprintf("**%s:** %q is no link to an entry: write see [`key`](#key)", f, v))
		}
	}
	switch {
	case len(out) > 0:
		return out
	case len(names) == 3:
		name, anchor := names[0], anchors[0]
		other, ok := all[anchor]
		one := func(l []string) bool { return l[0] == l[1] && l[1] == l[2] }
		switch {
		case !one(names) || !one(anchors):
			out = append(out, fmt.Sprintf("its three fields refer to different entries: %q, linked %q", names, anchors))
		case anchor == key:
			out = append(out, "refers to itself")
		case !ok:
			out = append(out, fmt.Sprintf("links #%s, which is no entry of the page", anchor))
		case anchor != name && !strings.HasPrefix(anchor, name+"."):
			out = append(out, fmt.Sprintf("names %s and links #%s, which is neither that key nor a key of that block", name, anchor))
		default:
			if _, _, chained := configSee(other.fields["Type"]); chained {
				out = append(out, fmt.Sprintf("links #%s, which refers on: link the entry that states the values", anchor))
			}
		}
		return out
	case len(names) > 0:
		return []string{`either all of Type, Default and Applies are "see" and a link, or none is`}
	}
	applies := e.fields["Applies"]
	values := codeSpans(applies)
	if len(values) == 0 || values[0].start != 0 {
		return []string{fmt.Sprintf("**Applies:** must start with one of %q as code", configApplies)}
	}
	for _, v := range values {
		if !slices.Contains(configApplies, v.content) {
			out = append(out, fmt.Sprintf("**Applies:** holds `%s`, want only %q as code", v.content, configApplies))
		}
	}
	return out
}

func TestConfigEntriesComplete(t *testing.T) {
	p := pageAt(t, configPage)
	all := configEntries(t, p)
	if len(all) == 0 {
		t.Fatalf("%s has no entries", p.path)
	}
	for _, key := range slices.Sorted(maps.Keys(all)) {
		for _, msg := range configEntryProblems(all, key) {
			t.Errorf("%s:%d: the entry %s %s", p.path, all[key].line, key, msg)
		}
	}

	// The table that opens the page defines the Applies values (C22).
	defined := make([]string, 0, len(configApplies))
	for _, r := range rows(p, "Applies values") {
		defined = append(defined, spans(r[0])...)
	}
	if !slices.Equal(defined, configApplies) {
		t.Errorf("%s: the table under \"Applies values\" defines %q, want %q", p.path, defined, configApplies)
	}

	// Each URL key says that parts of a URL are masked: they are not
	// write-only keys, and TestConfigSecretsMarked does not count them.
	for _, key := range configKeys() {
		if key != "url" && !strings.HasSuffix(key, ".url") {
			continue
		}
		if e, ok := all[key]; ok && !slices.Contains(spans(e.text), redact.Mask) {
			t.Errorf("%s:%d: the entry %s must say which parts of a URL are shown as `%s`", p.path, e.line, key, redact.Mask)
		}
	}
}

// TestConfigEntryRules pins configEntryProblems on entries written for it.
func TestConfigEntryRules(t *testing.T) {
	src := "---\ntitle: x\ndescription: x.\ntype: reference\n---\n\n" + strings.Join([]string{
		"### `ok`", "", "Text.", "", "- **Type:** string", "- **Default:** none", "- **Applies:** `live`", "",
		"### `ok.plain`", "", "**Type:** string", "**Default:** none", "**Applies:** `restart`", "**Secret:** write-only", "",
		"### `ok.two`", "", "- **Type:** string", "- **Default:** none", "- **Applies:** `outputs`, `live` or `rebuild`, by what differs", "",
		"### `ok.see`", "", "- **Type:** see [`ok`](#ok)", "- **Default:** see [`ok`](#ok)", "- **Applies:** see [`ok`](#ok)", "",
		"### `no.type`", "", "- **Default:** none", "- **Applies:** `live`", "",
		"### `no.applies`", "", "- **Type:** string", "- **Default:** none", "",
		"### `bad.applies`", "", "- **Type:** string", "- **Default:** none", "- **Applies:** `start`", "",
		"### `bad.second`", "", "- **Type:** string", "- **Default:** none", "- **Applies:** `live`, or `never`", "",
		"### `bad.prose`", "", "- **Type:** string", "- **Default:** none", "- **Applies:** at the next `restart`", "",
		"### `bad.secret`", "", "- **Type:** string", "- **Default:** none", "- **Applies:** `live`", "- **Secret:** yes", "",
		"### `see.mixed`", "", "- **Type:** see [`ok`](#ok)", "- **Default:** none", "- **Applies:** `live`", "",
		"### `see.two`", "", "- **Type:** see [`ok`](#ok)", "- **Default:** see [`ok.two`](#ok.two)", "- **Applies:** see [`ok`](#ok)", "",
		"### `ok.block`", "", "- **Type:** see [`no`](#no.type)", "- **Default:** see [`no`](#no.type)", "- **Applies:** see [`no`](#no.type)", "",
		"### `see.missing`", "", "- **Type:** see [`gone`](#gone)", "- **Default:** see [`gone`](#gone)", "- **Applies:** see [`gone`](#gone)", "",
		"### `see.links`", "", "- **Type:** see [`ok`](#ok)", "- **Default:** see [`ok`](#ok.plain)", "- **Applies:** see [`ok`](#ok)", "",
		"### `see.outside`", "", "- **Type:** see [`ok`](#no.type)", "- **Default:** see [`ok`](#no.type)", "- **Applies:** see [`ok`](#no.type)", "",
		"### `see.partial`", "", "- **Type:** see [`ok.pl`](#ok.plain)", "- **Default:** see [`ok.pl`](#ok.plain)", "- **Applies:** see [`ok.pl`](#ok.plain)", "",
		"### `see.self`", "", "- **Type:** see [`see.self`](#see.self)", "- **Default:** see [`see.self`](#see.self)", "- **Applies:** see [`see.self`](#see.self)", "",
		"### `see.chain`", "", "- **Type:** see [`ok.see`](#ok.see)", "- **Default:** see [`ok.see`](#ok.see)", "- **Applies:** see [`ok.see`](#ok.see)", "",
		"### `see.anchor`", "", "- **Type:** see [`ok`](#other)", "- **Default:** see [`ok`](#other)", "- **Applies:** see [`ok`](#other)", "",
		"### `see.bare`", "", "- **Type:** see ok", "- **Default:** see ok", "- **Applies:** see ok", "",
		"```text", "- **Type:** in a fence, not a field", "```", "",
		"## Next", "", "- **Type:** outside every entry",
	}, "\n") + "\n"
	p, err := parsePage("reference/sample.md", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	all := configEntries(t, p)
	want := map[string]string{
		"ok": "", "ok.plain": "", "ok.two": "", "ok.see": "", "ok.block": "",
		"no.type":     "has no **Type:**",
		"no.applies":  "has no **Applies:**",
		"bad.applies": "holds `start`",
		"bad.second":  "holds `never`",
		"bad.prose":   "must start with one of",
		"bad.secret":  `**Secret:** says "yes"`,
		"see.mixed":   "either all of",
		"see.two":     "different entries",
		"see.missing": "links #gone, which is no entry of the page",
		"see.links":   "different entries",
		"see.outside": "names ok and links #no.type, which is neither that key nor a key of that block",
		"see.partial": "names ok.pl and links #ok.plain, which is neither",
		"see.self":    "refers to itself",
		"see.chain":   "which refers on",
		"see.anchor":  "links #other, which is no entry of the page",
		"see.bare":    "is no link to an entry",
	}
	if got := slices.Sorted(maps.Keys(all)); !slices.Equal(got, slices.Sorted(maps.Keys(want))) {
		t.Fatalf("the sample's entries are %q", got)
	}
	for key, w := range want {
		got := configEntryProblems(all, key)
		switch {
		case w == "" && len(got) > 0:
			t.Errorf("the entry %s: %q, want no problem", key, got)
		case w != "" && !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, w) }):
			t.Errorf("the entry %s: %q, want a problem holding %q", key, got, w)
		}
	}
	if e := all["ok.plain"]; e.fields["Secret"] != configSecret || e.line != 15 || !strings.Contains(all["ok"].text, "Text.") {
		t.Errorf("the entry ok.plain: %+v", e)
	}
	if strings.Contains(all["see.bare"].text, "in a fence") || strings.Contains(all["see.bare"].text, "outside every entry") {
		t.Errorf("an entry's text holds a fence's or the next section's lines: %q", all["see.bare"].text)
	}

	// A field written twice, and one that is no field, fail.
	rec := &recorder{TB: t}
	twice, err := parsePage("reference/twice.md", []byte("### `a`\n\n- **Type:** string\n- **Type:** int\n- **Range:** 1 to 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	configEntries(rec, twice)
	if len(rec.errs) != 2 || !strings.Contains(rec.errs[0], "has Type twice") || !strings.Contains(rec.errs[1], `a field "Range"`) {
		t.Errorf("configEntries' errors: %q", rec.errs)
	}
}

// configComplete returns the text of the page's complete example: the one
// yaml config block under "## Complete example", as written.
func configComplete(t *testing.T, p page) fence {
	t.Helper()
	first, next := 0, 0
	for _, h := range headings(p) {
		switch {
		case h.level == 2 && h.text == "Complete example" && first == 0:
			first = h.line
		case h.level <= 2 && first != 0 && next == 0:
			next = h.line
		}
	}
	if first == 0 {
		t.Fatalf("%s has no \"## Complete example\" heading", p.path)
	}
	var found []fence
	for _, f := range fences(p) {
		if f.line > first && (next == 0 || f.line < next) && strings.Join(strings.Fields(f.info), " ") == "yaml config" {
			found = append(found, f)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s has %d yaml config blocks under \"## Complete example\", want 1", p.path, len(found))
	}
	return found[0]
}

// configMaskedKeys compares text, a config, with what config.Mask shows of
// it, node by node, and returns the keys whose value Mask replaced by
// exactly redact.Mask: each such scalar's dotted path, list indexes
// dropped, as its longest prefix among keys (the names of a map are not
// part of the key: streams.inputs.headers.Authorization is
// streams.inputs.headers). Anything else Mask changed is a problem, named
// by its path and never by a value: a key, a comment, or a scalar that is
// not the bare mask afterwards, which is a URL holding a secret part.
func configMaskedKeys(text []byte, keys []string) (masked []string, problems []string) {
	shown, err := config.Mask(text)
	if err != nil {
		return nil, []string{"config.Mask refuses the text"}
	}
	var before, after yaml.Node
	if err := yaml.Unmarshal(text, &before); err != nil {
		return nil, []string{"the text is no YAML"}
	}
	if err := yaml.Unmarshal(shown, &after); err != nil {
		return nil, []string{"the masked text is no YAML"}
	}
	found := map[string]bool{}
	var walk func(a, b *yaml.Node, path []string)
	walk = func(a, b *yaml.Node, path []string) {
		at := strings.Join(path, ".")
		if at == "" {
			at = "the top level"
		}
		if a.Kind != b.Kind || len(a.Content) != len(b.Content) {
			problems = append(problems, at+": config.Mask changed the shape of the value")
			return
		}
		if a.HeadComment != b.HeadComment || a.LineComment != b.LineComment || a.FootComment != b.FootComment {
			problems = append(problems, at+": config.Mask changed a comment: the example's comments must hold nothing it hides")
		}
		switch a.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(a.Content); i += 2 {
				if a.Content[i].Value != b.Content[i].Value {
					problems = append(problems, at+": config.Mask changed a key")
					continue
				}
				// A key's own comments are compared as any node's.
				walk(a.Content[i], b.Content[i], path)
				walk(a.Content[i+1], b.Content[i+1], append(slices.Clone(path), a.Content[i].Value))
			}
		case yaml.ScalarNode:
			switch {
			case a.Value == b.Value:
			case b.Value != redact.Mask:
				problems = append(problems, at+": config.Mask changed part of the value: the example must hold no URL with a secret part")
			default:
				key := ""
				for i := len(path); i > 0 && key == ""; i-- {
					if k := strings.Join(path[:i], "."); slices.Contains(keys, k) {
						key = k
					}
				}
				if key == "" {
					problems = append(problems, at+": config.Mask hides the value, and no key of the config file starts its path")
				} else {
					found[key] = true
				}
			}
		case yaml.DocumentNode, yaml.SequenceNode, yaml.AliasNode:
			for i := range a.Content {
				walk(a.Content[i], b.Content[i], path)
			}
		}
	}
	walk(&before, &after, nil)
	return slices.Sorted(maps.Keys(found)), problems
}

// configRTMPRE is an RTMP URL's scheme, in any case, the +insecure form
// included.
var configRTMPRE = regexp.MustCompile(`(?i)rtmps?(\+insecure)?://`)

func TestConfigSecretsMarked(t *testing.T) {
	p := pageAt(t, configPage)
	example := configComplete(t, p)
	// redact.RTMPKey masks the last path segment of every RTMP URL, so an
	// RTMP URL in the example, a comment's included, could never pass.
	if configRTMPRE.MatchString(example.body) {
		t.Errorf("%s:%d: the complete example holds an rtmp:// or rtmps:// URL: config.Mask masks every RTMP URL's key", p.path, example.line)
	}
	keys := configKeys()
	masked, problems := configMaskedKeys([]byte(substitute(example.body)), keys)
	for _, msg := range problems {
		t.Errorf("%s:%d: the complete example: %s", p.path, example.line, msg)
	}

	all := configEntries(t, p)
	var marked []string
	for _, key := range slices.Sorted(maps.Keys(all)) {
		if _, has := all[key].fields["Secret"]; has {
			marked = append(marked, key)
		}
	}
	for _, k := range masked {
		if !slices.Contains(marked, k) {
			t.Errorf("%s: config.Mask hides %s in the complete example, and its entry has no \"**Secret:** %s\"", p.path, k, configSecret)
		}
	}
	for _, k := range marked {
		if !slices.Contains(masked, k) {
			t.Errorf("%s:%d: the entry %s is marked \"**Secret:** %s\", and config.Mask hides no value of it in the complete example: set it there, or the mark is wrong",
				p.path, all[k].line, k, configSecret)
		}
	}
	if len(marked) == 0 {
		t.Errorf("%s marks no entry as a secret", p.path)
	}
}

// TestConfigMaskedKeys pins configMaskedKeys on a config written for it.
func TestConfigMaskedKeys(t *testing.T) {
	keys := []string{"sessions.token_secret", "streams.name", "streams.inputs.url", "streams.inputs.headers", "streams.outputs.srt_passphrase", "templates.outputs"}
	text := strings.Join([]string{
		"sessions:",
		"  token_secret: " + strings.Repeat("k", 32),
		"streams:",
		"  - name: a",
		"    inputs:",
		"      - url: https://example.net/a.m3u8",
		"        headers:",
		"          Authorization: Bearer docs-example",
		"          X.Key: docs-example",
		"  - name: b",
		"    outputs:",
		"      srt_passphrase: docs-example-passphrase",
		"templates:",
		"  - name: t",
		"    outputs:",
		"      srt_passphrase: docs-example-passphrase",
		"",
	}, "\n")
	masked, problems := configMaskedKeys([]byte(text), keys)
	want := []string{"sessions.token_secret", "streams.inputs.headers", "streams.outputs.srt_passphrase", "templates.outputs"}
	if !slices.Equal(masked, want) || len(problems) != 0 {
		t.Errorf("configMaskedKeys: %q, problems %q; want %q and none", masked, problems, want)
	}

	for _, c := range []struct{ name, text, want string }{
		{"a URL's password", "streams:\n  - name: a\n    inputs:\n      - url: rtsp://ops:docs-example-pw@example.net/a\n", "streams.inputs.url: config.Mask changed part of the value"},
		{"an RTMP key", "streams:\n  - name: a\n    inputs:\n      - url: rtmp://example.net/live/demo\n", "streams.inputs.url: config.Mask changed part of the value"},
		{"a secret query pair", "streams:\n  - name: a\n    inputs:\n      - url: srt://example.net:9000?passphrase=docs-example-passphrase\n", "streams.inputs.url: config.Mask changed part of the value"},
		{"a comment", "# srt_passphrase: docs-example-passphrase\nstreams: []\n", "config.Mask changed a comment"},
		{"a key outside the file's", "webhooks:\n  targets:\n    - secret: " + strings.Repeat("w", 32) + "\n", "webhooks.targets.secret: config.Mask hides the value, and no key"},
		{"no YAML", "a: [", "config.Mask refuses the text"},
	} {
		_, problems := configMaskedKeys([]byte(c.text), keys)
		if !slices.ContainsFunc(problems, func(s string) bool { return strings.Contains(s, c.want) }) {
			t.Errorf("%s: problems %q, want one holding %q", c.name, problems, c.want)
		}
		for _, msg := range problems {
			for _, secret := range []string{"docs-example", strings.Repeat("w", 8)} {
				if strings.Contains(msg, secret) {
					t.Errorf("%s: the problem %q quotes a value", c.name, msg)
				}
			}
		}
	}
}
