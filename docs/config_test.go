package docs_test

// The checks of the config reference, reference/config.md (M6c Task 6,
// R-DC3): its entries are exactly the keys of config.Document, each entry
// says its type, its default and how a change is applied, and the entries
// marked as secrets are exactly the keys config.Mask hides in the page's
// complete example.

import (
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmppush"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/markdown"
)

// configPage is the config reference, relative to docs/.
const configPage = "reference/config.md"

// configSections are the top-level keys of the config file in the order
// configKeys walks them: config.Document's, with streams before templates,
// so that a type both share (spec.Input) is documented under streams
// (R-DC3's canonical place). TestConfigKeysWalk holds it equal to the
// document's own keys.
var configSections = []string{"version", "server", "users", "sessions", "vod", "webhooks", "dvr", "streams", "templates", "policies"}

// configApplies are the values an entry's "Applies" may hold (R-DC3, C22).
// restart is a key read at start only, reported in restart_required. live
// outside streams is a key applied without a restart. On a stream's key the
// value is what the API answers for the stream after the edit
// (stream.Outcome's applied, TestConfigAppliesAreAnswers): outputs, live
// and rebuild are spec.Diff's three outcomes, metadata is the answer to the
// keys Diff leaves out (configMetadata), and stopped, started, deleted and
// created are the answers to the two keys that Diff is never asked about
// (configVaries).
var configApplies = []string{"restart", "live", "metadata", "outputs", "rebuild", "stopped", "started", "deleted", "created"}

// configMetadata are the stream's keys that spec.Diff does not compare: an
// edit of them alone is metadata (spec.Stream.SameMetadata,
// TestConfigMetadataKeys).
var configMetadata = []string{"streams.title", "streams.description", "streams.tags"}

// configDiffed are the Applies values of a stream's key that is one of
// spec.Diff's outcomes.
var configDiffed = []string{"outputs", "live", "rebuild"}

// configRestart are the keys outside server that the server reads at start
// only, each with where the code says so. Every key of server is one too,
// but the ones server.LiveKeys names (TestConfigRestartKeys holds both to
// the code).
var configRestart = map[string]string{
	"webhooks.file_root": "internal/server's apply lists it in restart_required when it differs from the root the server started with",
	"dvr.dir":            "config.DVR.Diff reports it, and apply appends that to restart_required",
}

// configVaries are the entries whose Applies holds more than one value:
// the values, in the page's order, and why no single one is true.
var configVaries = map[string]struct {
	values []string
	why    string
}{
	"streams.name": {
		[]string{"deleted", "created"},
		"a stream is its name: Manager.plan pairs the old and the new set by name, so spec.Diff is never asked, and a new name is the old stream deleted and another one created",
	},
	"streams.disabled": {
		[]string{"stopped", "started"},
		"Manager.plan answers a stream that is disabled before it asks spec.Diff (stopped: its supervisor is cancelled), and one that is enabled again has no supervisor to edit (started)",
	},
	"streams.template": {
		[]string{"outputs", "live", "rebuild"},
		"spec.Diff clears Template (Stream.effective): what the two resolved documents differ in decides",
	},
	"server.http.tls_listen": {configLiveWithTLS, configLiveWithTLSWhy},
	"server.rtmp.tls_listen": {configLiveWithTLS, configLiveWithTLSWhy},
	"server.rtsp.tls_listen": {configLiveWithTLS, configLiveWithTLSWhy},
	"server.rtsp.srtp":       {configLiveWithTLS, configLiveWithTLSWhy},
}

// configLiveWithTLS are the Applies values of a key of server that is
// applied without a restart only in a server that started with a
// certificate (the second list of server.LiveKeys), and
// configLiveWithTLSWhy says where the code decides.
var configLiveWithTLS = []string{"live", "restart"}

const configLiveWithTLSWhy = "internal/server's apply takes the key from the new text only when the process has a certificate store (server.LiveKeys' second list); without one it stays in restart_required"

// configAppliesProblems returns what is wrong with values, the code spans
// of the Applies line of the entry key, one text per problem. An entry
// named in configVaries holds exactly its values. Every other entry holds
// one: restart on a key of server that server.LiveKeys does not name and
// on a key of configRestart, and nowhere else; one of configDiffed on any
// other key of streams; live on the rest, which the apply path applies
// without a restart (C22).
func configAppliesProblems(key string, values []string) []string {
	if v, ok := configVaries[key]; ok {
		if !slices.Equal(values, v.values) {
			return []string{fmt.Sprintf("**Applies:** holds %q as code, want exactly %q: %s", values, v.values, v.why)}
		}
		return nil
	}
	if len(values) != 1 {
		return []string{fmt.Sprintf("**Applies:** holds %d values as code, %q: only the entries of configVaries hold more than one", len(values), values)}
	}
	section, _, _ := strings.Cut(key, ".")
	want, why := []string{"live"}, "the apply path applies the key without a restart"
	switch {
	case section == "server":
		if always, _ := server.LiveKeys(); slices.Contains(always, key) {
			why = "internal/server's apply puts the key in force at every apply (server.LiveKeys)"
			break
		}
		want, why = []string{"restart"}, "config.Server.Diff reports the key in restart_required: internal/server's apply does not take it from the new text"
	case configRestart[key] != "":
		want, why = []string{"restart"}, configRestart[key]
	case slices.Contains(configMetadata, key):
		want, why = []string{"metadata"}, "nothing that runs reads the key: spec.Diff leaves it out and Manager.plan answers metadata"
	case section == "streams":
		want, why = configDiffed, "a stream's key causes one of spec.Diff's outcomes"
	}
	if !slices.Contains(want, values[0]) {
		return []string{fmt.Sprintf("**Applies:** is `%s`, want one of %q: %s", values[0], want, why)}
	}
	return nil
}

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
// of any level. A field written twice in one entry, one that is not of
// configFields, or an entry heading with an explicit "{#id}" fails the
// test.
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
				// headings leaves an explicit id out of the heading's text, and
				// the id it would give the entry is not the key that the "see"
				// links and every other page link to.
				if m := headingRE.FindStringSubmatch(l); m != nil && idRE.MatchString(m[2]) {
					t.Errorf("%s:%d: the entry %s has an explicit {#id}: an entry's anchor is its key", p.path, n, cur)
				}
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
// span and every code span of it is one of configApplies; which of them an
// entry may hold is configAppliesProblems' rule, by its key. Secret, when
// there, says configSecret.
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
		problems := configEntryProblems(all, key)
		// The value itself, by the entry's key: an entry that refers on
		// states none, and one with a problem above has none to judge.
		if _, _, see := configSee(all[key].fields["Applies"]); len(problems) == 0 && !see {
			problems = configAppliesProblems(key, spans(all[key].fields["Applies"]))
		}
		for _, msg := range problems {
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

	// An entry heading with an explicit id fails: its anchor is no longer
	// its key. A heading that is no entry may have one.
	rec = &recorder{TB: t}
	ids, err := parsePage("reference/ids.md", []byte("## `a` {#top}\n\n### `a.b`\n\n### `a.c` {#c}  \n\n### Words {#words}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := configEntries(rec, ids); len(got) != 2 || len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "reference/ids.md:5: the entry a.c has an explicit {#id}") {
		t.Errorf("configEntries with explicit ids: %d entries, errors %q", len(got), rec.errs)
	}
}

// configExampleHeading is the "##" heading of the complete example.
const configExampleHeading = "Complete example"

// configComplete returns the text of the page's complete example: the one
// yaml config block under "## Complete example", as written.
func configComplete(t *testing.T, p page) fence {
	t.Helper()
	first, next := 0, 0
	for _, h := range headings(p) {
		switch {
		case h.level == 2 && h.text == configExampleHeading && first == 0:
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
				if key := configKeyAt(path, keys); key == "" {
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

// configKeyAt returns the key of keys that the value at path belongs to:
// the longest prefix of path that is one, or "". path has no list indexes,
// and the names of a map are not part of its key
// (streams.inputs.headers.Authorization is streams.inputs.headers).
func configKeyAt(path, keys []string) string {
	for i := len(path); i > 0; i-- {
		if k := strings.Join(path[:i], "."); slices.Contains(keys, k) {
			return k
		}
	}
	return ""
}

// configSetKeys returns the keys of keys that text, a config, sets: each
// key that a value of the text belongs to (configKeyAt), a value being a
// scalar that is not null, or an empty list or mapping. A value that
// belongs to no key is a problem, named by its path.
func configSetKeys(text []byte, keys []string) (set []string, problems []string) {
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return nil, []string{"the text is no YAML"}
	}
	found := map[string]bool{}
	var walk func(n *yaml.Node, path []string)
	walk = func(n *yaml.Node, path []string) {
		switch {
		case n.Kind == yaml.MappingNode && len(n.Content) > 0:
			for i := 0; i+1 < len(n.Content); i += 2 {
				walk(n.Content[i+1], append(slices.Clone(path), n.Content[i].Value))
			}
		case (n.Kind == yaml.DocumentNode || n.Kind == yaml.SequenceNode) && len(n.Content) > 0:
			for _, c := range n.Content {
				walk(c, path)
			}
		case n.Kind == yaml.ScalarNode && n.Tag == "!!null", len(path) == 0:
		default:
			if key := configKeyAt(path, keys); key != "" {
				found[key] = true
			} else {
				problems = append(problems, strings.Join(path, ".")+": no key of the config file starts its path")
			}
		}
	}
	walk(&doc, nil)
	return slices.Sorted(maps.Keys(found)), problems
}

// configExampleOmits are the keys that the complete example leaves unset,
// each with the reason. TestConfigExampleSetsEveryKey holds the example
// and the list below it on the page to them, so that a key added to the
// config file is set in the example, where TestConfigSecretsMarked sees
// whether config.Mask hides it.
var configExampleOmits = map[string]string{
	"streams.outputs.push.disabled":     "the example has no push target, for the reason of its url; a switch is no secret",
	"streams.outputs.push.name":         "the example has no push target, for the reason of its url; the name is for people, shown in the status, and no secret",
	"streams.outputs.push.url":          "a push target is an RTMP URL, and config.Mask masks the key of every RTMP URL, which TestConfigSecretsMarked refuses in the example; the key is no write-only secret",
	"streams.transcode.watermark.image": "a watermark sets a text or an image, never both, and the example's watermark is a text; an asset's name is no secret",
}

// configBulletRE is a list item, as the items below the complete example.
var configBulletRE = regexp.MustCompile(`^[-*][ \t]+(.*)$`)

// configStatedOmits reads the list under "## Complete example" that says
// what the example leaves out: each item starts with a code span that
// names a key of keys, or a block that holds keys (streams.outputs.push).
// It returns the keys named, a block as every key of it, and what is wrong
// with an item, by its line.
func configStatedOmits(p page, keys []string) (stated []string, problems []string) {
	inside := false
	_, in := scanFences(p)
	heads := map[int]heading{}
	for _, h := range headings(p) {
		heads[h.line] = h
	}
	for i, l := range p.lines {
		n := p.lineNo(i)
		if h, ok := heads[n]; ok {
			inside = h.level == 2 && h.text == configExampleHeading
			continue
		}
		m := configBulletRE.FindStringSubmatch(strings.TrimSpace(l))
		if !inside || in[i] != outside || m == nil {
			continue
		}
		first := codeSpans(m[1])
		if len(first) == 0 || first[0].start != 0 {
			problems = append(problems, fmt.Sprintf("line %d: the item must start with the key it names, as code", n))
			continue
		}
		name, found := first[0].content, false
		for _, k := range keys {
			if k == name || strings.HasPrefix(k, name+".") {
				stated, found = append(stated, k), true
			}
		}
		if !found {
			problems = append(problems, fmt.Sprintf("line %d: %s is no key of the config file and holds none", n, name))
		}
	}
	slices.Sort(stated)
	return slices.Compact(stated), problems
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

// TestConfigAppliesRules pins configAppliesProblems, the Applies value an
// entry may hold by its key.
func TestConfigAppliesRules(t *testing.T) {
	for _, c := range []struct {
		key    string
		values []string
		want   string
	}{
		{"server.log.format", []string{"restart"}, ""},
		{"server.log.format", []string{"live"}, "is `live`, want one of [\"restart\"]: config.Server.Diff"},
		{"server.api.docs", []string{"live"}, "want one of [\"restart\"]"}, // a key of server that is yet to come
		{"server.log.format", []string{"restart", "live"}, "holds 2 values as code"},
		{"server.log.level", []string{"live"}, ""},
		{"server.log.level", []string{"restart"}, "is `restart`, want one of [\"live\"]: internal/server's apply puts the key in force"},
		{"server.srt.latency_ms", []string{"live"}, ""},
		{"server.rtmp.listen", []string{"restart"}, "is `restart`, want one of [\"live\"]"},
		{"server.api.listen", []string{"live"}, "want one of [\"restart\"]"},
		{"server.rtsp.srtp", []string{"live", "restart"}, ""},
		{"server.http.tls_listen", []string{"live"}, "want exactly [\"live\" \"restart\"]: internal/server's apply takes the key"},
		{"server.http.tls_listen", []string{"restart"}, "want exactly [\"live\" \"restart\"]"},
		{"webhooks.file_root", []string{"restart"}, ""},
		{"webhooks.file_root", []string{"live"}, "want one of [\"restart\"]: internal/server's apply"},
		{"dvr.dir", []string{"restart"}, ""},
		{"dvr.dir", []string{"rebuild"}, "want one of [\"restart\"]: config.DVR.Diff"},
		{"version", []string{"live"}, ""},
		{"users.role", []string{"live"}, ""},
		{"users.role", []string{"restart"}, "is `restart`, want one of [\"live\"]"},
		{"sessions.max_token_ttl_sec", []string{"live", "restart"}, "holds 2 values as code"},
		{"templates.prefixes", []string{"rebuild"}, "is `rebuild`, want one of [\"live\"]"},
		{"webhooks.targets.url", []string{"stopped"}, "is `stopped`, want one of [\"live\"]"},
		{"streams.title", []string{"metadata"}, ""},
		{"streams.tags", []string{"live"}, "is `live`, want one of [\"metadata\"]"},
		{"streams.layout", []string{"metadata"}, "is `metadata`, want one of"},
		{"streams.outputs.hls", []string{"outputs"}, ""},
		{"streams.inputs.url", []string{"live"}, ""},
		{"streams.layout", []string{"rebuild"}, ""},
		{"streams.layout", []string{"restart"}, "is `restart`, want one of [\"outputs\" \"live\" \"rebuild\"]"},
		{"streams.layout", []string{"stopped"}, "is `stopped`, want one of"},
		{"streams.layout", []string{"created"}, "is `created`, want one of"},
		{"streams.layout", []string{"live", "rebuild"}, "only the entries of configVaries hold more than one"},
		{"streams.layout", nil, "holds 0 values as code"},
		{"streams.template", []string{"outputs", "live", "rebuild"}, ""},
		{"streams.template", []string{"rebuild"}, "want exactly [\"outputs\" \"live\" \"rebuild\"]: spec.Diff clears Template"},
		{"streams.name", []string{"deleted", "created"}, ""},
		{"streams.name", []string{"rebuild"}, "want exactly [\"deleted\" \"created\"]: a stream is its name"},
		{"streams.name", []string{"created", "deleted"}, "want exactly [\"deleted\" \"created\"]"},
		{"streams.disabled", []string{"stopped", "started"}, ""},
		{"streams.disabled", []string{"rebuild"}, "want exactly [\"stopped\" \"started\"]: Manager.plan answers"},
	} {
		got := configAppliesProblems(c.key, c.values)
		switch {
		case c.want == "" && len(got) > 0:
			t.Errorf("%s with %q: %q, want no problem", c.key, c.values, got)
		case c.want != "" && !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, c.want) }):
			t.Errorf("%s with %q: %q, want a problem holding %q", c.key, c.values, got, c.want)
		}
	}

	// The lists the rule reads hold only values and keys there are.
	keys := configKeys()
	for key, v := range configVaries {
		// A key of server in it is one of server.LiveKeys' second list
		// (TestConfigRestartKeys).
		ofStreams := strings.HasPrefix(key, "streams.") || strings.HasPrefix(key, "server.")
		if !slices.Contains(keys, key) || !ofStreams || len(v.values) < 2 || v.why == "" {
			t.Errorf("configVaries: %s is no key of streams or of server with several values and a reason", key)
		}
		for _, value := range v.values {
			if !slices.Contains(configApplies, value) {
				t.Errorf("configVaries: %s holds %q, which is no Applies value", key, value)
			}
		}
	}
	for _, value := range configDiffed {
		if !slices.Contains(configApplies, value) {
			t.Errorf("configDiffed holds %q, which is no Applies value", value)
		}
	}
}

// TestConfigMetadataKeys holds configMetadata to the code: of a stream's
// fields, exactly these make SameMetadata false, and an edit of one is no
// change to spec.Diff.
func TestConfigMetadataKeys(t *testing.T) {
	var got []string
	typ := reflect.TypeFor[spec.Stream]()
	for i := range typ.NumField() {
		var s spec.Stream
		configFill(reflect.ValueOf(&s).Elem().Field(i), 1)
		if s.SameMetadata(spec.Stream{}) {
			continue
		}
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("yaml"), ",")
		got = append(got, "streams."+name)
		if d := spec.Diff(spec.Stream{}, s); d != spec.ChangeNone {
			t.Errorf("%s: spec.Diff is %v, want no change", name, d)
		}
	}
	if !slices.Equal(got, configMetadata) {
		t.Errorf("SameMetadata compares %q, want %q", got, configMetadata)
	}
}

// configFill sets every leaf of v, a struct of the config, to a value made
// from n, so that two structs filled from different n differ in every key
// whatever the defaults are. A kind it does not know panics.
func configFill(v reflect.Value, n int) {
	switch k := v.Kind(); {
	case k == reflect.Struct:
		for i := range v.NumField() {
			configFill(v.Field(i), n)
		}
	case k == reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		configFill(v.Elem(), n)
	case k == reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		configFill(v.Index(0), n)
	case k == reflect.Map:
		key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		configFill(key, n)
		configFill(value, n)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, value)
	case k == reflect.String:
		v.SetString(fmt.Sprintf("v%d", n))
	case k == reflect.Bool:
		v.SetBool(n%2 == 1)
	case v.CanInt():
		v.SetInt(int64(n))
	case v.CanFloat():
		v.SetFloat(float64(n))
	default:
		panic(fmt.Sprintf("configFill: a %s is not known", v.Type()))
	}
}

// TestConfigRestartKeys holds the keys that configAppliesProblems wants
// marked restart to the code: config.Server.Diff reports every key of
// server, and no other, of which server.LiveKeys names the ones an apply
// puts in force (internal/server's TestLiveKeysAreInForce holds that list
// to the apply); config.DVR.Diff reports the dvr keys of configRestart.
func TestConfigRestartKeys(t *testing.T) {
	keys := configKeys()
	under := func(section string) []string {
		var out []string
		for _, k := range keys {
			if strings.HasPrefix(k, section+".") {
				out = append(out, k)
			}
		}
		slices.Sort(out)
		return out
	}

	var a, b config.Server
	configFill(reflect.ValueOf(&a).Elem(), 1)
	configFill(reflect.ValueOf(&b).Elem(), 2)
	if got, want := a.Diff(b), under("server"); !slices.Equal(got, want) {
		t.Errorf("config.Server.Diff of two servers that differ in every key:\n%q\nwant the keys of server:\n%q", got, want)
	}
	always, withTLS := server.LiveKeys()
	for _, k := range slices.Concat(always, withTLS) {
		if !slices.Contains(keys, k) {
			t.Errorf("server.LiveKeys names %s, which is no key of the config file", k)
		}
	}
	var varies []string
	for k, v := range configVaries {
		if strings.HasPrefix(k, "server.") {
			varies = append(varies, k)
			if !slices.Equal(v.values, configLiveWithTLS) {
				t.Errorf("configVaries holds %q for %s, want %q", v.values, k, configLiveWithTLS)
			}
		}
	}
	slices.Sort(varies)
	if !slices.Equal(varies, withTLS) {
		t.Errorf("the keys of server in configVaries are %q, want the second list of server.LiveKeys, %q", varies, withTLS)
	}

	var c, d config.DVR
	configFill(reflect.ValueOf(&c).Elem(), 1)
	configFill(reflect.ValueOf(&d).Elem(), 2)
	var want []string
	for _, k := range slices.Sorted(maps.Keys(configRestart)) {
		if !slices.Contains(keys, k) {
			t.Errorf("configRestart names %s, which is no key of the config file", k)
		}
		if strings.HasPrefix(k, "dvr.") {
			want = append(want, k)
		}
	}
	if got := c.Diff(d); !slices.Equal(got, want) {
		t.Errorf("config.DVR.Diff of two sections that differ in every key: %q, want configRestart's %q", got, want)
	}
}

// TestConfigAppliesAreAnswers holds the Applies values of a stream's key to
// what the API answers for a stream: the enum of Outcome.applied in
// openapi.json, without unchanged, which no key causes.
func TestConfigAppliesAreAnswers(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "internal", "api", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Enum []string `json:"enum"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	answers := slices.DeleteFunc(slices.Clone(doc.Components.Schemas["Outcome"].Properties["applied"].Enum), func(s string) bool { return s == "unchanged" })
	slices.Sort(answers)
	stream := slices.DeleteFunc(slices.Clone(configApplies), func(s string) bool { return s == "restart" })
	slices.Sort(stream)
	if len(answers) == 0 || !slices.Equal(stream, answers) {
		t.Errorf("the Applies values of a stream's key are %q, and the API answers %q", stream, answers)
	}
}

// TestConfigSetKeys pins configSetKeys and configStatedOmits on texts
// written for them.
func TestConfigSetKeys(t *testing.T) {
	keys := []string{"version", "server.log.level", "streams.name", "streams.inputs.url", "streams.inputs.headers", "streams.inputs.pids", "streams.layout", "streams.outputs.push.url", "templates.inputs"}
	text := strings.Join([]string{
		"version: 1",
		"server:",
		"  log:",
		"    level:", // null: not set
		"streams:",
		"  - name: a",
		"    inputs:",
		"      - url: https://example.net/a.m3u8",
		"        headers: {X-Key: docs-example}",
		"  - name: b",
		"    layout: []",
		"    inputs:",
		"      - pids: [1, 2]",
		"templates:",
		"  - inputs:",
		"      - url: publish://",
		"",
	}, "\n")
	set, problems := configSetKeys([]byte(text), keys)
	want := []string{"streams.inputs.headers", "streams.inputs.pids", "streams.inputs.url", "streams.layout", "streams.name", "templates.inputs", "version"}
	if !slices.Equal(set, want) || len(problems) != 0 {
		t.Errorf("configSetKeys: %q, problems %q; want %q and none", set, problems, want)
	}
	for _, c := range []struct{ name, text, want string }{
		{"a value outside the keys", "streams:\n  - colour: red\n", "streams.colour: no key of the config file starts its path"},
		{"an empty block", "streams:\n  - outputs:\n      push: []\n", "streams.outputs.push: no key of the config file starts its path"},
		{"no YAML", "a: [", "the text is no YAML"},
	} {
		if _, problems := configSetKeys([]byte(c.text), keys); !slices.Contains(problems, c.want) {
			t.Errorf("%s: problems %q, want %q", c.name, problems, c.want)
		}
	}

	p, err := parsePage("reference/sample.md", []byte(strings.Join([]string{
		"## Other", "", "- `version`: not under the example's heading", "",
		"## Complete example", "", "```yaml config", "- `streams.name`: in a fence", "```", "",
		"It leaves out:", "",
		"- `streams.outputs.push`, a block.",
		"* `streams.layout`: a key.",
		"- The key `version`, named late.",
		"- `streams.outputs`: holds a key.",
		"- `streams.out`: half a name.",
		"", "### Deeper", "", "- `version`: under another heading", "",
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	stated, problems := configStatedOmits(p, keys)
	wantProblems := []string{
		"line 15: the item must start with the key it names, as code",
		"line 17: streams.out is no key of the config file and holds none",
	}
	if want := []string{"streams.layout", "streams.outputs.push.url"}; !slices.Equal(stated, want) || !slices.Equal(problems, wantProblems) {
		t.Errorf("configStatedOmits: %q, problems %q; want %q and %q", stated, problems, want, wantProblems)
	}
}

// TestConfigExampleSetsEveryKey ties the complete example to the keys of
// the config file: it sets every key but configExampleOmits, and the list
// below it on the page names exactly those. A key that is documented and
// not set there would escape TestConfigSecretsMarked.
func TestConfigExampleSetsEveryKey(t *testing.T) {
	p := pageAt(t, configPage)
	example := configComplete(t, p)
	keys := configKeys()
	set, problems := configSetKeys([]byte(substitute(example.body)), keys)
	for _, msg := range problems {
		t.Errorf("%s:%d: the complete example: %s", p.path, example.line, msg)
	}
	for _, k := range keys {
		_, omitted := configExampleOmits[k]
		switch isSet := slices.Contains(set, k); {
		case !isSet && !omitted:
			t.Errorf("%s:%d: the complete example does not set %s: set it, or name it in configExampleOmits and in the list below the example", p.path, example.line, k)
		case isSet && omitted:
			t.Errorf("%s:%d: the complete example sets %s, which configExampleOmits says it leaves out", p.path, example.line, k)
		}
	}
	for k, why := range configExampleOmits {
		if !slices.Contains(keys, k) || why == "" {
			t.Errorf("configExampleOmits: %s is no key of the config file with a reason", k)
		}
	}

	stated, problems := configStatedOmits(p, keys)
	for _, msg := range problems {
		t.Errorf("%s: the list below the complete example: %s", p.path, msg)
	}
	if want := slices.Sorted(maps.Keys(configExampleOmits)); !slices.Equal(stated, want) {
		t.Errorf("%s: the list below the complete example names %q, and the example leaves out %q", p.path, stated, want)
	}
}

// configReloadPage is the how-to that shows the answers of a reload.
const configReloadPage = "how-to/reload-the-config.md"

// TestConfigStatusSample holds the two answers that the reload how-to
// shows to the types the API writes them from, and the status sample's two
// times to how the server sets them: apply sets loaded_at
// (internal/server/apply.go), and Reload sets last_reload_at after apply
// has returned, each from time.Now, which encoding/json prints with the
// fraction of the second.
func TestConfigStatusSample(t *testing.T) {
	p := pageAt(t, configReloadPage)
	strict := func(f fence, into any) {
		t.Helper()
		dec := json.NewDecoder(strings.NewReader(f.body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(into); err != nil {
			t.Fatalf("%s:%d: the answer is not what the API writes: %v", p.path, f.line, err)
		}
	}
	var results, statuses []fence
	for _, f := range fences(p) {
		switch {
		case f.info != "json":
		case strings.Contains(f.body, `"loaded_at"`):
			statuses = append(statuses, f)
		case strings.Contains(f.body, `"streams"`):
			results = append(results, f)
		}
	}
	if len(results) != 1 || len(statuses) != 1 {
		t.Fatalf("%s shows %d reload answers and %d statuses, want one of each", p.path, len(results), len(statuses))
	}
	var res api.ApplyResult
	strict(results[0], &res)
	if len(res.Streams) == 0 || res.ETag == "" {
		t.Errorf("%s:%d: the reload answer names no stream or no ETag", p.path, results[0].line)
	}

	f := statuses[0]
	var st api.ConfigStatus
	strict(f, &st)
	var raw map[string]any
	if err := json.Unmarshal([]byte(f.body), &raw); err != nil {
		t.Fatal(err)
	}
	if st.LastReloadAt == nil {
		t.Fatalf("%s:%d: the status after a reload has a last_reload_at", p.path, f.line)
	}
	for key, at := range map[string]time.Time{"loaded_at": st.LoadedAt, "last_reload_at": *st.LastReloadAt} {
		written, _ := raw[key].(string)
		printed, err := json.Marshal(at)
		if err != nil {
			t.Fatal(err)
		}
		if string(printed) != `"`+written+`"` {
			t.Errorf("%s:%d: %s is written %q, and the server prints that time as %s", p.path, f.line, key, written, printed)
		}
		if at.Nanosecond() == 0 {
			t.Errorf("%s:%d: %s is a whole second: the server prints time.Now(), with the fraction of the second", p.path, f.line, key)
		}
	}
	if d := st.LastReloadAt.Sub(st.LoadedAt); d <= 0 || d >= time.Second {
		t.Errorf("%s:%d: last_reload_at is %v after loaded_at: a reload that worked sets loaded_at in the apply and last_reload_at just after it, so the two are never equal", p.path, f.line, d)
	}

	// The table below the sample names fields of the status only.
	fields := map[string]bool{}
	for i := range reflect.TypeFor[api.ConfigStatus]().NumField() {
		name, _, _ := strings.Cut(reflect.TypeFor[api.ConfigStatus]().Field(i).Tag.Get("json"), ",")
		fields[name] = true
	}
	named := rows(p, "Check it worked")
	if len(named) == 0 {
		t.Errorf("%s has no table under \"Check it worked\"", p.path)
	}
	for _, r := range named {
		if s := spans(r[0]); len(s) != 1 || !fields[s[0]] {
			t.Errorf("%s: the table under \"Check it worked\" names %s, which is no field of the status", p.path, r[0])
		}
	}
}

// configSchemeRE is a code span that is a URL scheme and nothing more, as
// `rtmps://`.
var configSchemeRE = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://$`)

// TestConfigClaims holds entries of the config reference to the code where
// the first review found the page looser than it. Each claim is asked of
// the code first, so that a change of the code fails here and names the
// entry to rewrite.
func TestConfigClaims(t *testing.T) {
	p := pageAt(t, configPage)
	all := configEntries(t, p)
	entry := func(t *testing.T, key string) (text string, code []string) {
		t.Helper()
		e, ok := all[key]
		if !ok {
			t.Fatalf("%s has no entry %s", p.path, key)
		}
		return strings.Join(strings.Fields(e.text), " "), spans(e.text)
	}
	// parse checks a config of one editor, a token secret and the given
	// sections as the server checks its config file.
	parse := func(sections string) error {
		const head = "version: 1\nusers:\n  - name: ops\n    role: editor\n    password: <password-hash>\nsessions:\n  token_secret: <token-secret>\n"
		return checkConfig([]byte(substitute(head + sections)))
	}

	// internal/config/templates.go: max_streams and publish_auth need
	// prefixes, and only an open template, one with prefixes and without
	// publish_auth, needs a cap.
	t.Run("templates.max_streams", func(t *testing.T) {
		const prefixed = "    prefixes: [cams]\n    inputs:\n      - url: publish://\n"
		for _, c := range []struct{ name, keys, refused string }{
			{"no prefixes, no cap", "", ""},
			{"no prefixes, a cap", "    max_streams: 5\n", "max_streams: needs prefixes"},
			{"no prefixes, publish_auth", "    publish_auth: true\n", "publish_auth: needs prefixes"},
			{"prefixes, open, no cap", prefixed, "max_streams"},
			{"prefixes, open, a cap", prefixed + "    max_streams: 50\n", ""},
			{"prefixes, publish_auth, no cap", prefixed + "    publish_auth: true\n", ""},
		} {
			err := parse("templates:\n  - name: cams\n" + c.keys)
			switch {
			case c.refused == "" && err != nil:
				t.Fatalf("%s: the server refuses it: %v", c.name, err)
			case c.refused != "" && (err == nil || !strings.Contains(err.Error(), c.refused)):
				t.Fatalf("%s: %v, want an error holding %q", c.name, err, c.refused)
			}
		}
		text, _ := entry(t, "templates.max_streams")
		if want := "A template with prefixes and without `publish_auth` needs a value from 1 to 1000"; !strings.Contains(text, want) {
			t.Errorf("%s: the entry templates.max_streams must say %q: a template without prefixes leaves the key at 0", p.path, want)
		}
		if !strings.Contains(text, "A template without prefixes") {
			t.Errorf("%s: the entry templates.max_streams must say what a template without prefixes writes", p.path)
		}
	})

	// internal/output/rtmppush's checkTarget: the schemes of a push target,
	// and its path of an app and a stream key.
	t.Run("streams.outputs.push.url", func(t *testing.T) {
		h := hub.New(hub.Options{})
		accepts := func(target string) bool {
			_, err := rtmppush.New(h, target, rtmppush.Options{})
			return err == nil
		}
		var want []string
		for _, scheme := range []string{"rtmp://", "rtmps://", "rtmp+insecure://", "rtmps+insecure://", "srt://", "https://"} {
			if accepts(scheme + "relay.example.net/live/demo") {
				want = append(want, scheme)
			}
		}
		text, code := entry(t, "streams.outputs.push.url")
		var named []string
		for _, c := range code {
			if configSchemeRE.MatchString(c) && !slices.Contains(named, c) {
				named = append(named, c)
			}
		}
		if len(want) == 0 || !slices.Equal(named, want) {
			t.Errorf("%s: the entry streams.outputs.push.url names the schemes %q, and the server accepts %q", p.path, named, want)
		}
		if accepts("rtmp://relay.example.net/live") || accepts("rtmp://relay.example.net/") {
			t.Fatal("rtmppush accepts a target without an app or without a stream key")
		}
		if want := "an app and a stream key"; !strings.Contains(text, want) {
			t.Errorf("%s: the entry streams.outputs.push.url must say that the URL's path holds %s", p.path, want)
		}
		// A scheme that gives up the peer's identity carries its caution.
		for _, scheme := range want {
			if !strings.HasSuffix(scheme, "+insecure://") {
				continue
			}
			found := false
			for _, l := range strings.Split(all["streams.outputs.push.url"].text, "\n") {
				found = found || strings.HasPrefix(l, "> **Caution:**") && slices.Contains(spans(l), scheme)
			}
			if !found {
				t.Errorf("%s: the entry streams.outputs.push.url names `%s` without a \"> **Caution:**\" that names it", p.path, scheme)
			}
		}
	})

	// internal/vod's checkRoot: a mount may not be, contain or lie inside
	// a system directory. The entry names each as the path it is.
	t.Run("vod.path", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the system directories are a Unix rule")
		}
		refused := func(dir string) bool {
			_, errs := vod.New([]vod.Mount{{Name: "movies", Path: dir}})
			return len(errs) > 0
		}
		if refused("/srv/media/movies") {
			t.Fatal("vod.New refuses a directory of the install layout")
		}
		_, code := entry(t, "vod.path")
		for _, dir := range systemDirs {
			if !refused(dir) || !refused(dir+"/media") || !refused("/") {
				t.Fatalf("vod.New accepts %s, a directory inside it, or the root directory", dir)
			}
			if !slices.Contains(code, dir) {
				t.Errorf("%s: the entry vod.path does not name the system directory `%s`", p.path, dir)
			}
		}
		for _, c := range code {
			if strings.HasPrefix(c, "/") && !refused(c) {
				t.Errorf("%s: the entry vod.path names `%s`, which the server accepts as a mount's directory", p.path, c)
			}
		}
	})

	// The route shapes, as the style guide's placeholders write them:
	// spec.JoinName names the stream that a publisher to <prefix>/<seg>
	// makes, and a stream plays under <app>/<name>.
	t.Run("routes", func(t *testing.T) {
		name := spec.JoinName("<prefix>", "<seg>")
		if !spec.ValidName(substitute(name)) {
			t.Fatalf("spec.JoinName gives %q, which is no stream name once filled in", name)
		}
		if _, code := entry(t, "templates.prefixes"); !slices.Contains(code, "<prefix>/<seg>") || !slices.Contains(code, name) {
			t.Errorf("%s: the entry templates.prefixes must show the route `<prefix>/<seg>` and the stream `%s` that it makes", p.path, name)
		}
		for _, key := range []string{"server.rtmp.app", "server.rtsp.app", "server.srt.app"} {
			if _, code := entry(t, key); !slices.Contains(code, "<app>/<name>") {
				t.Errorf("%s: the entry %s must show the route `<app>/<name>`", p.path, key)
			}
		}
	})
}
