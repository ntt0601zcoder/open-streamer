package release

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The shape of the workflows (the plan's R-RL4, R-RL9 and R-RL12): triggers, permissions, which job may write,
// publish's condition and its two modes, pinned actions, no tag trigger, the coverage skip. These tests see only
// this tree: a tag pushed onto an older commit runs that commit's files (R-RL13).

// workflowsDir is .github/workflows, from this package.
const workflowsDir = "../../.github/workflows"

// releaseFiles are the workflows of the release flow.
var releaseFiles = []string{"release.yml", "release-gate.yml", "promoted.yml"}

// pin is an action's commit and the version its comment names.
type pin struct {
	commit  string
	version string
}

// releasePins are the only actions the three release workflows use (Global Constraints, first list).
var releasePins = map[string]pin{
	"actions/checkout":          {"3d3c42e5aac5ba805825da76410c181273ba90b1", "v7.0.1"},
	"actions/setup-go":          {"d8cbb8045d7f43706b9177cceb36c1f91a6644d5", "v7.1.0"},
	"actions/upload-artifact":   {"cf430e030ddbb5b0abf93d22962f4752f3646cd9", "v7.0.2"},
	"actions/download-artifact": {"9000827ccba6bdab643e8b6fd33ac0654aef8333", "v8.0.2"},
}

// transcoderPins are the actions of ci.yml's transcoder jobs, whose artifacts a release publishes (Global
// Constraints, second list).
var transcoderPins = map[string]pin{
	"actions/checkout":              {"11d5960a326750d5838078e36cf38b85af677262", "v4.4.0"},
	"actions/setup-go":              {"40f1582b2485089dde7abd97c1529aa768e1baff", "v5.6.0"},
	"actions/upload-artifact":       {"ea165f8d65b6e75b540449e92b4886f43607fa02", "v4.6.2"},
	"golangci/golangci-lint-action": {"4afd733a84b1f43292c63897423277bb7f4313a9", "v8.0.0"},
}

var pinnedRE = regexp.MustCompile(`^[\w-]+/[\w-]+@[0-9a-f]{40}$`)

// The values the release workflows repeat.
const (
	publishIf  = "${{ !cancelled() && github.event_name == 'push' && github.ref == 'refs/heads/release' && needs.plan.result == 'success' && (needs.plan.outputs.todo != 'true' || needs.build.result == 'success') }}"
	todoIf     = "needs.plan.outputs.todo == 'true'"
	dispatchIf = "github.event_name == 'workflow_dispatch'"
	tagOutput  = "${{ needs.plan.outputs.tag }}"
	token      = "${{ github.token }}"
	repository = "${{ github.repository }}"
	releaseDir = "${{ runner.temp }}/release"
	publishRun = `sh scripts/release/publish.sh "$RUNNER_TEMP/release"`
)

// workflow is one file, decoded twice: as plain values, and as nodes for the comments.
type workflow struct {
	name string
	text string
	doc  map[string]any
	root *yaml.Node
}

func loadWorkflow(t *testing.T, name string) workflow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(workflowsDir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return parseWorkflow(t, name, string(b))
}

func parseWorkflow(t *testing.T, name, text string) workflow {
	t.Helper()
	w := workflow{name: name, text: text}
	if err := yaml.Unmarshal([]byte(text), &w.doc); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(text), &n); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	if n.Kind != yaml.DocumentNode || len(n.Content) != 1 {
		t.Fatalf("%s is not one YAML document", name)
	}
	w.root = n.Content[0]
	return w
}

// code is text without its comment lines, which may name what the code must not hold.
func code(text string) string {
	var out []string
	for line := range strings.Lines(text) {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "")
}

// asMap is v as a mapping, or nil when v is not one.
func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func (w workflow) jobs(t *testing.T) map[string]any {
	t.Helper()
	j := asMap(w.doc["jobs"])
	if len(j) == 0 {
		t.Fatalf("%s has no jobs", w.name)
	}
	return j
}

// job is the job name of w; the test stops when it is missing, so no assertion passes for want of a job.
func (w workflow) job(t *testing.T, name string) map[string]any {
	t.Helper()
	j := asMap(w.jobs(t)[name])
	if j == nil {
		t.Fatalf("%s has no job %s", w.name, name)
	}
	return j
}

// steps are a job's steps, each a mapping.
func steps(t *testing.T, what string, job map[string]any) []map[string]any {
	t.Helper()
	list, _ := job["steps"].([]any)
	out := make([]map[string]any, 0, len(list))
	for i, s := range list {
		m := asMap(s)
		if m == nil {
			t.Fatalf("%s: step %d is not a mapping", what, i)
		}
		out = append(out, m)
	}
	return out
}

// stepUsing is the one step of job whose uses starts with action + "@".
func stepUsing(t *testing.T, what string, job map[string]any, action string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, s := range steps(t, what, job) {
		if u, _ := s["uses"].(string); strings.HasPrefix(u, action+"@") {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s: %d steps use %s, want 1", what, len(found), action)
	}
	return found[0]
}

// runSteps are the steps of job that have a run key.
func runSteps(t *testing.T, what string, job map[string]any) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, s := range steps(t, what, job) {
		if _, ok := s["run"]; ok {
			out = append(out, s)
		}
	}
	return out
}

func equal(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got  %#v\n want %#v", what, got, want)
	}
}

// mapping finds key in the mapping node n.
func mapping(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// use is one uses: value and the comment on its line.
type use struct {
	value   string
	comment string
}

// uses lists every uses: under n, in file order, job-level ones included.
func uses(n *yaml.Node) []use {
	var out []use
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == "uses" {
					out = append(out, use{value: n.Content[i+1].Value, comment: n.Content[i+1].LineComment})
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	return out
}

// checkPinned reports a use that is not an action of pins at its commit, with "# <version>" as its comment.
func checkPinned(t *testing.T, what string, u use, pins map[string]pin) {
	t.Helper()
	if !pinnedRE.MatchString(u.value) {
		t.Errorf("%s: uses %q is not pinned by commit", what, u.value)
		return
	}
	action, commit, _ := strings.Cut(u.value, "@")
	p, ok := pins[action]
	if !ok {
		t.Errorf("%s: uses %q is not one of the pinned actions", what, u.value)
		return
	}
	if commit != p.commit || u.comment != "# "+p.version {
		t.Errorf("%s: uses %q %q, want %s@%s # %s", what, u.value, u.comment, action, p.commit, p.version)
	}
}

// TestReleaseTriggers: release.yml's on is exactly {push: {branches: [release]}, workflow_dispatch: nil}.
func TestReleaseTriggers(t *testing.T) {
	w := loadWorkflow(t, "release.yml")
	equal(t, "release.yml on", w.doc["on"], map[string]any{
		"push":              map[string]any{"branches": []any{"release"}},
		"workflow_dispatch": nil,
	})
}

// TestNoTagTrigger: no file under .github/workflows has on.push.tags. (It proves this tree only: a tag pushed
// onto an older commit runs that commit's files, R-RL13.) A push trigger without a branch filter runs on tags
// too, and create runs on a new tag, so each is refused as well; so is pull_request_target.
func TestNoTagTrigger(t *testing.T) {
	var files []string
	for _, pattern := range []string{"*.yml", "*.yaml"} {
		m, err := filepath.Glob(filepath.Join(workflowsDir, pattern))
		if err != nil {
			t.Fatalf("list the workflows: %v", err)
		}
		files = append(files, m...)
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	for _, want := range append([]string{"ci.yml"}, releaseFiles...) {
		if !slices.Contains(names, want) {
			t.Fatalf("%s is not among the workflows %v", want, names)
		}
	}
	for _, name := range names {
		w := loadWorkflow(t, name)
		for event, cfg := range triggers(t, w) {
			switch event {
			case "create", "pull_request_target":
				t.Errorf("%s runs on %s", name, event)
			case "push":
				p := asMap(cfg)
				if _, ok := p["tags"]; ok {
					t.Errorf("%s runs on pushed tags", name)
				}
				if _, ok := p["tags-ignore"]; ok {
					t.Errorf("%s runs on pushed tags (tags-ignore)", name)
				}
				_, branches := p["branches"]
				_, ignore := p["branches-ignore"]
				if !branches && !ignore {
					t.Errorf("%s runs on every push, tags included: name its branches", name)
				}
			}
		}
	}
}

// triggers is w's on as a mapping of event to configuration, whichever of the three forms it is written in.
func triggers(t *testing.T, w workflow) map[string]any {
	t.Helper()
	switch on := w.doc["on"].(type) {
	case string:
		return map[string]any{on: nil}
	case []any:
		out := make(map[string]any, len(on))
		for _, e := range on {
			s, _ := e.(string)
			out[s] = nil
		}
		return out
	case map[string]any:
		return on
	default:
		t.Fatalf("%s: on is %#v", w.name, w.doc["on"])
		return nil
	}
}

// permissionErrors lists what breaks the permission rules of TestReleasePermissions, by file name.
func permissionErrors(files map[string]map[string]any) []string {
	read := map[string]any{"contents": "read"}
	write := map[string]any{"contents": "write"}
	docs := map[string]any{"contents": "read", "pages": "write", "id-token": "write"}
	var errs []string
	for _, name := range slices.Sorted(maps.Keys(files)) {
		doc := files[name]
		if !reflect.DeepEqual(doc["permissions"], read) {
			errs = append(errs, name+": the top permissions are not exactly {contents: read}")
		}
		jobs := asMap(doc["jobs"])
		for _, jn := range slices.Sorted(maps.Keys(jobs)) {
			perm, has := asMap(jobs[jn])["permissions"]
			where := name + " job " + jn
			if p := asMap(perm); p != nil {
				_, pages := p["pages"]
				_, idToken := p["id-token"]
				if (pages || idToken) && (name != "promoted.yml" || jn != "docs") {
					errs = append(errs, where+" holds pages or id-token")
				}
				if name == "promoted.yml" && p["contents"] == "write" {
					errs = append(errs, where+" holds contents: write")
				}
			}
			switch {
			case name == "release.yml" && jn == "publish":
				if !reflect.DeepEqual(perm, write) {
					errs = append(errs, where+": permissions are not exactly {contents: write}")
				}
			case name == "promoted.yml" && jn == "docs":
				if has && !reflect.DeepEqual(perm, docs) {
					errs = append(errs, where+": permissions are not exactly {contents: read, pages: write, id-token: write}")
				}
			case has:
				errs = append(errs, where+" has a permissions key")
			}
		}
	}
	if pub := asMap(asMap(files["release.yml"]["jobs"])["publish"]); pub == nil {
		errs = append(errs, "release.yml has no job publish")
	}
	return errs
}

// TestReleasePermissions: release.yml's top permissions are exactly {contents: read}; the only job with a
// permissions key is publish, with exactly {contents: write}. release-gate.yml: {contents: read}, no job override.
// promoted.yml: top {contents: read}; the one job that may have a permissions key is a job named docs (M6c's),
// with exactly {contents: read, pages: write, id-token: write}; check has none. No job in any of the three files
// other than promoted.yml's docs holds pages or id-token, and no job anywhere in promoted.yml holds contents: write.
// Today promoted.yml has no docs job, so its exemption is tested with a fixture YAML in the test itself (one docs job
// with those three permissions passes; the same job with contents: write, or a job named other with pages: write, fails).
func TestReleasePermissions(t *testing.T) {
	files := map[string]map[string]any{}
	texts := map[string]string{}
	for _, name := range releaseFiles {
		w := loadWorkflow(t, name)
		files[name] = w.doc
		texts[name] = w.text
	}
	if errs := permissionErrors(files); len(errs) != 0 {
		t.Errorf("the workflows:\n%s", strings.Join(errs, "\n"))
	}
	if _, has := loadWorkflow(t, "promoted.yml").job(t, "check")["permissions"]; has {
		t.Error("promoted.yml's check has a permissions key")
	}
	// Every permissions key of release.yml is one of the two blocks above.
	if n := strings.Count(code(texts["release.yml"]), "permissions:"); n != 2 {
		t.Errorf("release.yml has %d permissions keys, want 2", n)
	}
	for _, name := range releaseFiles {
		if c := code(texts[name]); strings.Contains(c, "write-all") || strings.Contains(c, "read-all") {
			t.Errorf("%s names write-all or read-all", name)
		}
	}

	// The exemption of M6c's docs job, on fixtures: a copy of one file with the job set to this YAML, whatever
	// job of that name the file already holds.
	const docsJob = `needs: check
permissions:
%s
uses: ./.github/workflows/docs.yml
with:
  tag: ${{ needs.check.outputs.tag }}
`
	const docsPerms = "  contents: read\n  pages: write\n  id-token: write"
	for _, c := range []struct {
		name, file, job, perms string
		ok                     bool
	}{
		{"docs-allowed", "promoted.yml", "docs", docsPerms, true},
		{"docs-contents-write", "promoted.yml", "docs", "  contents: write\n  pages: write\n  id-token: write", false},
		{"docs-extra-scope", "promoted.yml", "docs", docsPerms + "\n  actions: read", false},
		{"docs-fewer", "promoted.yml", "docs", "  pages: write\n  id-token: write", false},
		{"docs-write-all", "promoted.yml", "docs", "  contents: read\n  pages: write\n  id-token: write\n  actions: write", false},
		{"other-pages", "promoted.yml", "other", "  pages: write", false},
		{"other-id-token", "promoted.yml", "other", "  id-token: write", false},
		{"other-read", "promoted.yml", "other", "  contents: read", false},
		{"check-docs-perms", "promoted.yml", "check", docsPerms, false},
		{"docs-in-release", "release.yml", "docs", docsPerms, false},
		{"docs-in-gate", "release-gate.yml", "docs", docsPerms, false},
	} {
		t.Run("fixture/"+c.name, func(t *testing.T) {
			var job map[string]any
			if err := yaml.Unmarshal([]byte(strings.Replace(docsJob, "%s", c.perms, 1)), &job); err != nil {
				t.Fatalf("decode the fixture job: %v", err)
			}
			doc := parseWorkflow(t, c.file, texts[c.file]).doc
			asMap(doc["jobs"])[c.job] = job
			fixture := maps.Clone(files)
			fixture[c.file] = doc
			errs := permissionErrors(fixture)
			if c.ok && len(errs) != 0 {
				t.Errorf("refused:\n%s", strings.Join(errs, "\n"))
			}
			if !c.ok && len(errs) == 0 {
				t.Error("accepted")
			}
		})
	}
}

// TestReleaseConcurrency: the group is "${{ github.event_name == 'push' && 'release' || 'rehearsal' }}" and
// cancel-in-progress is false. No job of release.yml has a group of its own, and no other workflow uses the
// groups release or rehearsal, so nothing can take a release's waiting place.
func TestReleaseConcurrency(t *testing.T) {
	w := loadWorkflow(t, "release.yml")
	equal(t, "release.yml concurrency", w.doc["concurrency"], map[string]any{
		"group":              "${{ github.event_name == 'push' && 'release' || 'rehearsal' }}",
		"cancel-in-progress": false,
	})
	for name, j := range w.jobs(t) {
		if _, ok := asMap(j)["concurrency"]; ok {
			t.Errorf("release.yml job %s has a concurrency key", name)
		}
	}
	files, err := filepath.Glob(filepath.Join(workflowsDir, "*.y*ml"))
	if err != nil {
		t.Fatalf("list the workflows: %v", err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		if name == "release.yml" {
			continue
		}
		o := loadWorkflow(t, name)
		groups := []any{o.doc["concurrency"]}
		for _, j := range asMap(o.doc["jobs"]) {
			groups = append(groups, asMap(j)["concurrency"])
		}
		for _, c := range groups {
			g, _ := c.(string)
			if m := asMap(c); m != nil {
				g, _ = m["group"].(string)
			}
			if g == "release" || g == "rehearsal" || strings.Contains(g, "'release'") || strings.Contains(g, "'rehearsal'") {
				t.Errorf("%s uses the concurrency group %q", name, g)
			}
		}
	}
	p := loadWorkflow(t, "promoted.yml")
	equal(t, "promoted.yml concurrency", p.doc["concurrency"], map[string]any{"group": "promoted", "cancel-in-progress": false})
}

// TestPublishJob: if is publishIf; exactly one step has run, and it is
// `sh scripts/release/publish.sh "$RUNNER_TEMP/release"`, with env RELEASE_TODO "${{ needs.plan.outputs.todo }}";
// the download-artifact step has if "needs.plan.outputs.todo == 'true'"; the checkout step has sparse-checkout
// "scripts/release" and persist-credentials false; no step uses setup-go.
func TestPublishJob(t *testing.T) {
	w := loadWorkflow(t, "release.yml")
	j := w.job(t, "publish")
	equal(t, "publish if", j["if"], publishIf)
	equal(t, "publish needs", j["needs"], []any{"plan", "build"})
	all := steps(t, "publish", j)
	if len(all) != 3 {
		t.Fatalf("publish has %d steps, want 3 (checkout, download, publish.sh)", len(all))
	}
	runs := runSteps(t, "publish", j)
	if len(runs) != 1 {
		t.Fatalf("publish has %d run steps, want 1", len(runs))
	}
	equal(t, "publish run", runs[0]["run"], publishRun)
	equal(t, "publish env", runs[0]["env"], map[string]any{
		"GH_TOKEN":     token,
		"GH_REPO":      repository,
		"TAG":          tagOutput,
		"RELEASE_TODO": "${{ needs.plan.outputs.todo }}",
	})
	dl := stepUsing(t, "publish", j, "actions/download-artifact")
	equal(t, "publish download if", dl["if"], todoIf)
	equal(t, "publish download with", dl["with"], map[string]any{"name": "release", "path": releaseDir})
	co := stepUsing(t, "publish", j, "actions/checkout")
	equal(t, "publish checkout with", co["with"], map[string]any{"sparse-checkout": "scripts/release", "persist-credentials": false})
	for _, s := range all {
		u, _ := s["uses"].(string)
		if strings.Contains(u, "setup-go") || strings.Contains(u, "setup-node") {
			t.Errorf("publish uses %s: it builds nothing", u)
		}
	}
}

// TestRehearseJob: if is "github.event_name == 'workflow_dispatch'"; its run step's env has RELEASE_DRY_RUN "1"
// and no RELEASE_TODO.
func TestRehearseJob(t *testing.T) {
	w := loadWorkflow(t, "release.yml")
	j := w.job(t, "rehearse")
	equal(t, "rehearse if", j["if"], dispatchIf)
	equal(t, "rehearse needs", j["needs"], []any{"plan", "build"})
	runs := runSteps(t, "rehearse", j)
	if len(runs) != 1 {
		t.Fatalf("rehearse has %d run steps, want 1", len(runs))
	}
	equal(t, "rehearse run", runs[0]["run"], publishRun)
	equal(t, "rehearse env", runs[0]["env"], map[string]any{
		"GH_TOKEN":        token,
		"GH_REPO":         repository,
		"TAG":             tagOutput,
		"RELEASE_DRY_RUN": "1",
	})
	dl := stepUsing(t, "rehearse", j, "actions/download-artifact")
	equal(t, "rehearse download with", dl["with"], map[string]any{"name": "release", "path": releaseDir})
	co := stepUsing(t, "rehearse", j, "actions/checkout")
	equal(t, "rehearse checkout with", co["with"], map[string]any{"sparse-checkout": "scripts/release", "persist-credentials": false})
	if n := len(steps(t, "rehearse", j)); n != 3 {
		t.Errorf("rehearse has %d steps, want 3", n)
	}
}

// TestEveryCheckoutDropsCredentials: in release.yml, release-gate.yml and promoted.yml every actions/checkout step
// has persist-credentials false. No step of the three names a ref or a repository: each checks out the commit of
// its run, from this repository.
func TestEveryCheckoutDropsCredentials(t *testing.T) {
	for _, name := range releaseFiles {
		w := loadWorkflow(t, name)
		checkouts := 0
		for jn, j := range w.jobs(t) {
			for i, s := range steps(t, name+" "+jn, asMap(j)) {
				with := asMap(s["with"])
				for _, k := range []string{"ref", "repository"} {
					if _, ok := with[k]; ok {
						t.Errorf("%s job %s step %d has %s", name, jn, i, k)
					}
				}
				if u, _ := s["uses"].(string); strings.HasPrefix(u, "actions/checkout@") {
					checkouts++
					if with["persist-credentials"] != false {
						t.Errorf("%s job %s step %d keeps the token in the checkout", name, jn, i)
					}
				}
			}
		}
		if checkouts == 0 {
			t.Errorf("%s has no checkout", name)
		}
		if a, b := strings.Count(w.text, "actions/checkout@"), strings.Count(w.text, "persist-credentials: false"); a != b {
			t.Errorf("%s: %d checkouts, %d persist-credentials: false", name, a, b)
		}
	}
}

// TestActionsPinned: in those three files every uses that does not start with "./" matches
// ^[\w-]+/[\w-]+@[0-9a-f]{40}$, and is one of the four pins of Global Constraints with its version as the comment.
// A local uses is a workflow of this repository.
func TestActionsPinned(t *testing.T) {
	for _, name := range releaseFiles {
		w := loadWorkflow(t, name)
		list := uses(w.root)
		if len(list) == 0 {
			t.Errorf("%s uses no action", name)
		}
		for _, u := range list {
			if strings.HasPrefix(u.value, "./") {
				if !strings.HasPrefix(u.value, "./.github/workflows/") || strings.Contains(u.value, "..") {
					t.Errorf("%s: uses %q is not a workflow of this repository", name, u.value)
				}
				continue
			}
			checkPinned(t, name, u, releasePins)
		}
	}
}

// TestTranscoderJobsPinned: in ci.yml's jobs transcoder-amd64 and transcoder-arm64, whose artifacts a release
// publishes, every uses matches the same pattern, and the four actions are at the commits of Global Constraints.
func TestTranscoderJobsPinned(t *testing.T) {
	w := loadWorkflow(t, "ci.yml")
	jobs := mapping(w.root, "jobs")
	for name, want := range map[string][]string{
		"transcoder-amd64": {"actions/checkout", "actions/setup-go", "golangci/golangci-lint-action", "actions/upload-artifact"},
		"transcoder-arm64": {"actions/checkout", "actions/setup-go", "actions/upload-artifact"},
	} {
		j := mapping(jobs, name)
		if j == nil {
			t.Fatalf("ci.yml has no job %s", name)
		}
		var got []string
		for _, u := range uses(j) {
			checkPinned(t, "ci.yml "+name, u, transcoderPins)
			action, _, _ := strings.Cut(u.value, "@")
			got = append(got, action)
		}
		equal(t, "ci.yml "+name+" actions", got, want)
	}
}

// TestBuildJob: release.yml's build job has timeout-minutes 45, no permissions key, and its checkout has
// persist-credentials false. It has no if, so it runs only when ci succeeded; it downloads the two ostranscoder
// bundles ci built in this run and hands them to build.sh, then uploads release.
func TestBuildJob(t *testing.T) {
	w := loadWorkflow(t, "release.yml")
	j := w.job(t, "build")
	equal(t, "build timeout-minutes", j["timeout-minutes"], 45)
	if _, ok := j["permissions"]; ok {
		t.Error("build has a permissions key")
	}
	if _, ok := j["if"]; ok {
		t.Error("build has an if: it must run only after ci succeeded")
	}
	equal(t, "build needs", j["needs"], []any{"plan", "ci"})
	equal(t, "build env", j["env"], map[string]any{"TAG": tagOutput})
	equal(t, "build checkout with", stepUsing(t, "build", j, "actions/checkout")["with"], map[string]any{"persist-credentials": false})
	equal(t, "build setup-go with", stepUsing(t, "build", j, "actions/setup-go")["with"], map[string]any{"go-version-file": "go.mod", "cache": false})
	equal(t, "build download with", stepUsing(t, "build", j, "actions/download-artifact")["with"], map[string]any{
		"pattern":        "ostranscoder-*",
		"path":           "${{ runner.temp }}/bundles",
		"merge-multiple": true,
	})
	runs := runSteps(t, "build", j)
	if len(runs) != 1 {
		t.Fatalf("build has %d run steps, want 1", len(runs))
	}
	equal(t, "build run", runs[0]["run"], `sh scripts/release/build.sh "$TAG" "$RUNNER_TEMP/release" "$RUNNER_TEMP/bundles"`)
	equal(t, "build upload with", stepUsing(t, "build", j, "actions/upload-artifact")["with"], map[string]any{
		"name":              "release",
		"path":              releaseDir,
		"if-no-files-found": "error",
		"retention-days":    7,
		"compression-level": 0,
	})
	if n := len(steps(t, "build", j)); n != 5 {
		t.Errorf("build has %d steps, want 5", n)
	}

	// ci.yml's bundles are what build.sh reads: ostranscoder-amd64.tar and ostranscoder-arm64.tar, from the
	// artifacts ostranscoder-<arch>, and no other job uploads an artifact that pattern would take.
	ci := loadWorkflow(t, "ci.yml")
	for name, cfg := range ci.jobs(t) {
		jm := asMap(cfg)
		for _, s := range steps(t, "ci.yml "+name, jm) {
			u, _ := s["uses"].(string)
			if !strings.HasPrefix(u, "actions/upload-artifact@") {
				continue
			}
			with := asMap(s["with"])
			art, _ := with["name"].(string)
			arch := strings.TrimPrefix(name, "transcoder-")
			if name != "transcoder-amd64" && name != "transcoder-arm64" {
				if strings.HasPrefix(art, "ostranscoder-") {
					t.Errorf("ci.yml job %s uploads %s, which build would take as a bundle", name, art)
				}
				continue
			}
			equal(t, "ci.yml "+name+" OSTX_ARCH", asMap(jm["env"])["OSTX_ARCH"], arch)
			equal(t, "ci.yml "+name+" artifact", with["name"], "ostranscoder-${{ env.OSTX_ARCH }}")
			equal(t, "ci.yml "+name+" artifact path", with["path"], "ostranscoder-${{ env.OSTX_ARCH }}.tar")
		}
	}
}

// TestPlanJob: plan reads the whole history, runs plan.sh in the mode of the event, and gives tag and todo.
func TestPlanJob(t *testing.T) {
	w := loadWorkflow(t, "release.yml")
	j := w.job(t, "plan")
	if _, ok := j["needs"]; ok {
		t.Error("plan has needs")
	}
	equal(t, "plan timeout-minutes", j["timeout-minutes"], 5)
	equal(t, "plan outputs", j["outputs"], map[string]any{
		"tag":  "${{ steps.plan.outputs.tag }}",
		"todo": "${{ steps.plan.outputs.todo }}",
	})
	equal(t, "plan checkout with", stepUsing(t, "plan", j, "actions/checkout")["with"], map[string]any{"fetch-depth": 0, "persist-credentials": false})
	runs := runSteps(t, "plan", j)
	if len(runs) != 1 {
		t.Fatalf("plan has %d run steps, want 1", len(runs))
	}
	equal(t, "plan step id", runs[0]["id"], "plan")
	equal(t, "plan env", runs[0]["env"], map[string]any{"MODE": "${{ github.event_name == 'push' && 'release' || 'rehearse' }}"})
	equal(t, "plan run", runs[0]["run"], `if [ "$MODE" = release ]; then
  sh scripts/release/plan.sh >> "$GITHUB_OUTPUT"
else
  sh scripts/release/plan.sh --rehearse >> "$GITHUB_OUTPUT"
fi
`)
	if n := len(steps(t, "plan", j)); n != 2 {
		t.Errorf("plan has %d steps, want 2", n)
	}
	equal(t, "release.yml jobs", slices.Sorted(maps.Keys(w.jobs(t))), []string{"build", "ci", "plan", "publish", "rehearse"})
}

// TestReleaseConditions: release.yml has these conditions and no other, each whole: build in particular has
// none, so it never runs after a failed ci. release-gate.yml has none.
func TestReleaseConditions(t *testing.T) {
	for name, want := range map[string]map[string]any{
		"release.yml": {
			"ci":               todoIf,
			"publish":          publishIf,
			"publish/steps[1]": todoIf,
			"rehearse":         dispatchIf,
		},
		"release-gate.yml": {},
	} {
		w := loadWorkflow(t, name)
		got := map[string]any{}
		for jn, j := range w.jobs(t) {
			jm := asMap(j)
			if v, ok := jm["if"]; ok {
				got[jn] = v
			}
			for i, s := range steps(t, name+" "+jn, jm) {
				if v, ok := s["if"]; ok {
					got[jn+"/steps["+strconv.Itoa(i)+"]"] = v
				}
			}
		}
		equal(t, name+" conditions", got, want)
	}
	if strings.Contains(code(loadWorkflow(t, "release.yml").text), "always()") {
		t.Error("release.yml uses always()")
	}
}

// TestNoSecretInTheOpen: the token reaches only the steps that call gh, as github.token in env; no run script
// holds an expression, sets -x, or reads a secret.
func TestNoSecretInTheOpen(t *testing.T) {
	ghSteps := map[string]int{"release.yml": 2, "release-gate.yml": 0, "promoted.yml": 1}
	for _, name := range releaseFiles {
		w := loadWorkflow(t, name)
		for _, bad := range []string{"secrets.", "GITHUB_TOKEN", "set -x", "pull_request_target", "-rc", "prerelease=", "ref_name", "check-tag"} {
			if strings.Contains(code(w.text), bad) {
				t.Errorf("%s holds %q", name, bad)
			}
		}
		tokens := 0
		for jn, j := range w.jobs(t) {
			jm := asMap(j)
			if _, ok := asMap(jm["env"])["GH_TOKEN"]; ok {
				t.Errorf("%s job %s sets GH_TOKEN for every step", name, jn)
			}
			for i, s := range steps(t, name+" "+jn, jm) {
				run, _ := s["run"].(string)
				if strings.Contains(run, "${{") {
					t.Errorf("%s job %s step %d: an expression inside the run script", name, jn, i)
				}
				if v, ok := asMap(s["env"])["GH_TOKEN"]; ok {
					tokens++
					if v != token || !strings.Contains(run, "scripts/release/") {
						t.Errorf("%s job %s step %d: GH_TOKEN %q outside a release script's step", name, jn, i, v)
					}
				}
			}
		}
		if n := strings.Count(code(w.text), "GH_TOKEN"); tokens != ghSteps[name] || n != ghSteps[name] {
			t.Errorf("%s gives GH_TOKEN to %d steps (%d in the text), want %d", name, tokens, n, ghSteps[name])
		}
	}
}

// The conditions of ci.yml's required jobs test and coverage. Both judge the shards of the suite, and GitHub counts a
// skipped required check as passed, so always() keeps them from being skipped when a shard was not a success. A
// release run skips coverage.
const (
	testIf     = "${{ always() }}"
	coverageIf = "${{ always() && !inputs.release }}"
)

// shardJob is ci.yml's matrix job, one job per shard of the suite.
const shardJob = "test-shard"

// transcoderJobs are ci.yml's jobs whose artifacts a release publishes.
var transcoderJobs = []string{"transcoder-amd64", "transcoder-arm64"}

// ciCoverageErrors judges ci.yml's jobs, decoded: only test and coverage have a job-level if, exactly testIf and
// coverageIf; both need exactly shardJob, and first check its result (shardCheckErrors); no job or step of the three
// goes on after an error; no job needs coverage (as a name or in a list), since it would be skipped with it in a
// release run; and no step of a transcoder job has an if naming github.event_name or inputs, since a release run would
// skip that step (the bundle the release publishes) where a pull request runs it.
func ciCoverageErrors(doc map[string]any) []string {
	var errs []string
	jobs := asMap(doc["jobs"])
	conditions := map[string]string{"test": testIf, "coverage": coverageIf}
	for _, name := range []string{shardJob, "test", "coverage"} {
		j := asMap(jobs[name])
		if j == nil {
			errs = append(errs, "ci.yml has no job "+name)
			continue
		}
		list, _ := j["steps"].([]any)
		for i, st := range append([]any{j}, list...) {
			if _, ok := asMap(st)["continue-on-error"]; ok {
				errs = append(errs, fmt.Sprintf("ci.yml job %s has continue-on-error (step %d, 0 for the job)", name, i))
			}
		}
		if name == shardJob {
			continue
		}
		if j["needs"] != shardJob {
			errs = append(errs, fmt.Sprintf("ci.yml job %s's needs is %#v, want %q", name, j["needs"], shardJob))
		}
		errs = append(errs, shardCheckErrors(name, list)...)
	}
	for _, name := range slices.Sorted(maps.Keys(jobs)) {
		j := asMap(jobs[name])
		cond, has := j["if"]
		want, judge := conditions[name]
		switch {
		case judge && cond != want:
			errs = append(errs, fmt.Sprintf("ci.yml %s's if is %#v, want %q", name, cond, want))
		case !judge && has:
			errs = append(errs, fmt.Sprintf("ci.yml job %s has an if: %#v", name, cond))
		}
		var needs []any
		switch n := j["needs"].(type) {
		case nil:
		case string:
			needs = []any{n}
		case []any:
			needs = n
		default:
			errs = append(errs, fmt.Sprintf("ci.yml job %s's needs is not a name or a list: %#v", name, n))
		}
		if slices.Contains(needs, any("coverage")) {
			errs = append(errs, "ci.yml job "+name+" needs coverage")
		}
	}
	for _, name := range transcoderJobs {
		j := asMap(jobs[name])
		if j == nil {
			errs = append(errs, "ci.yml has no job "+name)
			continue
		}
		list, _ := j["steps"].([]any)
		for i, st := range list {
			cond, has := asMap(st)["if"]
			c := fmt.Sprint(cond)
			if has && (strings.Contains(c, "event_name") || strings.Contains(c, "inputs")) {
				errs = append(errs, fmt.Sprintf("ci.yml job %s step %d has an if naming the event or inputs: %q", name, i, c))
			}
		}
	}
	return errs
}

// shardCheckRun is the script of the first step of test and coverage, where SHARDS is the shard job's result.
const shardCheckRun = "echo \"test-shard: $SHARDS\"\n[ \"$SHARDS\" = success ]\n"

// shardCheckErrors judges the steps of job, test or coverage: the first, which has no condition, fails unless the
// shard job's result is success, and no other step runs after a failed one.
func shardCheckErrors(job string, steps []any) []string {
	var errs []string
	if len(steps) == 0 || !reflect.DeepEqual(asMap(steps[0]), map[string]any{
		"name": "Every shard passed",
		"env":  map[string]any{"SHARDS": "${{ needs." + shardJob + ".result }}"},
		"run":  shardCheckRun,
	}) {
		errs = append(errs, "ci.yml job "+job+"'s first step is not the check of the shards' result")
	}
	for i, st := range steps {
		if cond, ok := asMap(st)["if"]; ok {
			errs = append(errs, fmt.Sprintf("ci.yml job %s step %d has an if: %#v", job, i, cond))
		}
	}
	return errs
}

// TestShardResultGatesRequiredChecks runs the check that test and coverage start with (ciCoverageErrors holds both to
// it) as the runner does, for each result a needed job can have: only success passes.
func TestShardResultGatesRequiredChecks(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash, the runner's shell, is not on PATH")
	}
	for result, pass := range map[string]bool{
		"success": true, "failure": false, "cancelled": false, "skipped": false, "": false, "success failure": false,
	} {
		cmd := exec.CommandContext(t.Context(), bash, "-e", "-c", shardCheckRun)
		cmd.Env = append(os.Environ(), "SHARDS="+result)
		if out, err := cmd.CombinedOutput(); (err == nil) != pass {
			t.Errorf("the shards' result %q: passes %v, want %v\n%s", result, err == nil, pass, out)
		}
	}
}

// shardMatrixErrors judges the names of the shards: packages-1-of-M to packages-M-of-M, soak-1-of-S to soak-S-of-S,
// then e2e-1-of-N to e2e-N-of-N, each once and in order, which together are the whole suite (cmd/osci).
func shardMatrixErrors(names []any) []string {
	count := map[string]int{}
	for _, n := range names {
		s, _ := n.(string)
		set, _, _ := strings.Cut(s, "-")
		count[set]++
	}
	want := make([]any, 0, len(names))
	for _, set := range []string{"packages", "soak", "e2e"} {
		if count[set] == 0 {
			return []string{fmt.Sprintf("the shards %v have no part of %s", names, set)}
		}
		for i := 1; i <= count[set]; i++ {
			want = append(want, fmt.Sprintf("%s-%d-of-%d", set, i, count[set]))
		}
	}
	if !reflect.DeepEqual(names, want) {
		return []string{fmt.Sprintf("the shards are %v, want %v", names, want)}
	}
	return nil
}

// TestShardMatrix: the matrix of ci.yml's shard job is the whole suite, each part once; every shard runs whatever
// becomes of the others, through make test-shard, and uploads its coverage profile under its own name; and coverage
// reads the profiles of every shard.
func TestShardMatrix(t *testing.T) {
	ci := loadWorkflow(t, "ci.yml")
	j := ci.job(t, shardJob)
	strategy := asMap(j["strategy"])
	equal(t, "strategy keys", slices.Sorted(maps.Keys(strategy)), []string{"fail-fast", "matrix"})
	equal(t, "fail-fast", strategy["fail-fast"], false)
	matrix := asMap(strategy["matrix"])
	equal(t, "matrix keys", slices.Sorted(maps.Keys(matrix)), []string{"shard"})
	names, _ := matrix["shard"].([]any)
	if errs := shardMatrixErrors(names); errs != nil {
		t.Fatal(strings.Join(errs, "\n"))
	}
	equal(t, "shard env", j["env"], map[string]any{"SHARD": "${{ matrix.shard }}"})

	// The conditions of the steps: what one shard does for all, and the peers that only internal/e2e needs. A condition
	// that names a shard the matrix no longer has would skip its step for good.
	got := map[string]any{}
	for _, s := range steps(t, shardJob, j) {
		if cond, ok := s["if"]; ok {
			got[fmt.Sprint(s["name"])] = cond
		}
	}
	equal(t, "the shards' conditions", got, map[string]any{
		"Build openstreamer for Linux, Windows and macOS": fmt.Sprintf("matrix.shard == '%v'", names[0]),
		"Install a pinned ffmpeg 8 (OS_FFMPEG8)":          "startsWith(matrix.shard, 'e2e-')",
		"Start MediaMTX for RTSP":                         "startsWith(matrix.shard, 'e2e-')",
		"Stop MediaMTX for RTSP":                          "${{ always() && startsWith(matrix.shard, 'e2e-') }}",
	})

	run := stepNamed(ci.jobs(t), shardJob, "Run the shard")
	equal(t, "the shard's run", run["run"], `make test-shard SHARD="$SHARD" PROFILE="$RUNNER_TEMP/coverage-$SHARD.out"`)
	up := stepUsing(t, shardJob, j, "actions/upload-artifact")
	equal(t, "the shard's upload", up["with"], map[string]any{
		"name":              "coverage-${{ matrix.shard }}",
		"path":              "${{ runner.temp }}/coverage-${{ matrix.shard }}.out",
		"if-no-files-found": "error",
		"retention-days":    7,
	})

	cov := ci.job(t, "coverage")
	equal(t, "coverage's download", stepUsing(t, "coverage", cov, "actions/download-artifact")["with"], map[string]any{
		"pattern": "coverage-*", "path": "${{ runner.temp }}/coverage", "merge-multiple": true,
	})
	scripts := runSteps(t, "coverage", cov)
	runs := make([]any, 0, len(scripts))
	for _, s := range scripts {
		runs = append(runs, s["run"])
	}
	equal(t, "coverage's scripts", runs, []any{
		shardCheckRun,
		`go run ./cmd/osci merge coverage.out "$RUNNER_TEMP"/coverage/coverage-*.out`,
		"make covercheck",
	})

	for _, names := range [][]any{
		nil,
		{"packages-1-of-1"},
		{"e2e-1-of-1"},
		{"packages-1-of-1", "e2e-1-of-1"},
		{"soak-1-of-1", "e2e-1-of-1"},
		{"packages", "soak-1-of-1", "e2e-1-of-1"},
		{"packages-1-of-1", "soak-1-of-1", "e2e-1-of-2"},
		{"packages-1-of-2", "soak-1-of-1", "e2e-1-of-1"},
		{"packages-1-of-1", "soak-2-of-2", "e2e-1-of-1"},
		{"packages-1-of-1", "soak-1-of-1", "e2e-1-of-3", "e2e-2-of-3"},
		{"packages-1-of-1", "soak-1-of-1", "e2e-1-of-2", "e2e-1-of-2"},
		{"packages-1-of-1", "soak-1-of-1", "e2e-1-of-2", "e2e-2-of-3"},
		{"packages-1-of-1", "packages-1-of-1", "soak-1-of-1", "e2e-1-of-1"},
		{"packages-1-of-1", "soak-1-of-1", "e2e-1-of-1", "other-1-of-1"},
	} {
		if shardMatrixErrors(names) == nil {
			t.Errorf("the shards %v are accepted", names)
		}
	}
}

// TestReleaseRunsCIWithoutCoverage: release.yml's ci job uses ./.github/workflows/ci.yml with {release: true} and
// if "needs.plan.outputs.todo == 'true'"; ci.yml's on.workflow_call.inputs.release is {type: boolean, default: false};
// ci.yml passes ciCoverageErrors, and so does each fixture below that keeps the rule, while each that breaks it fails.
func TestReleaseRunsCIWithoutCoverage(t *testing.T) {
	w := loadWorkflow(t, "release.yml")
	equal(t, "release.yml ci", w.job(t, "ci"), map[string]any{
		"needs": "plan",
		"if":    todoIf,
		"uses":  "./.github/workflows/ci.yml",
		"with":  map[string]any{"release": true},
	})
	ci := loadWorkflow(t, "ci.yml")
	on := asMap(ci.doc["on"])
	equal(t, "ci.yml on", slices.Sorted(maps.Keys(on)), []string{"pull_request", "workflow_call"})
	call := asMap(on["workflow_call"])
	equal(t, "ci.yml workflow_call keys", slices.Sorted(maps.Keys(call)), []string{"inputs"})
	inputs := asMap(call["inputs"])
	equal(t, "ci.yml inputs", slices.Sorted(maps.Keys(inputs)), []string{"release"})
	rel := maps.Clone(asMap(inputs["release"]))
	if d, _ := rel["description"].(string); d == "" {
		t.Error("ci.yml's input release has no description")
	}
	delete(rel, "description")
	equal(t, "ci.yml input release", rel, map[string]any{"type": "boolean", "default": false})
	if errs := ciCoverageErrors(ci.doc); len(errs) != 0 {
		t.Errorf("ci.yml:\n%s", strings.Join(errs, "\n"))
	}

	// Fixtures: a fresh copy of ci.yml with one job changed by edit. The steps they edit must exist.
	for _, st := range [][2]string{
		{"transcoder-amd64", "Tar the bundle"}, {"transcoder-arm64", "Tar the bundle"}, {"transcoder-arm64", "Bundle ostranscoder"},
	} {
		if stepNamed(ci.jobs(t), st[0], st[1]) == nil {
			t.Fatalf("ci.yml job %s has no step %q", st[0], st[1])
		}
	}
	for _, c := range []struct {
		name string
		edit func(jobs map[string]any)
		ok   bool
	}{
		{"as-is", func(map[string]any) {}, true},
		{"needs-transcoder-list", func(j map[string]any) { asMap(j[shardJob])["needs"] = []any{"transcoder-amd64", "vet"} }, true},
		{"test-needs-more", func(j map[string]any) { asMap(j["test"])["needs"] = []any{shardJob, "vet"} }, false},
		{"test-needs-nothing", func(j map[string]any) { delete(asMap(j["test"]), "needs") }, false},
		{"test-no-if", func(j map[string]any) { delete(asMap(j["test"]), "if") }, false},
		{"test-not-cancelled", func(j map[string]any) { asMap(j["test"])["if"] = "${{ !cancelled() }}" }, false},
		{"test-no-check", func(j map[string]any) { asMap(j["test"])["steps"] = []any{map[string]any{"run": "true"}} }, false},
		{"test-check-if", func(j map[string]any) { stepNamed(j, "test", "Every shard passed")["if"] = "success()" }, false},
		{"coverage-step-if", func(j map[string]any) {
			stepNamed(j, "coverage", "Merge the shards' profiles")["if"] = "always()"
		}, false},
		{"coverage-needs-test", func(j map[string]any) { asMap(j["coverage"])["needs"] = "test" }, false},
		{"coverage-if-release-only", func(j map[string]any) { asMap(j["coverage"])["if"] = "${{ !inputs.release }}" }, false},
		{"shards-if", func(j map[string]any) { asMap(j[shardJob])["if"] = "github.event_name == 'pull_request'" }, false},
		{"shards-continue", func(j map[string]any) { asMap(j[shardJob])["continue-on-error"] = true }, false},
		{"shards-step-continue", func(j map[string]any) { stepNamed(j, shardJob, "Run the shard")["continue-on-error"] = true }, false},
		{"shards-missing", func(j map[string]any) { delete(j, shardJob) }, false},
		{"step-if-always", func(j map[string]any) { stepNamed(j, "transcoder-amd64", "Tar the bundle")["if"] = "always()" }, true},
		{"test-if-event", func(j map[string]any) { asMap(j["test"])["if"] = "github.event_name == 'pull_request'" }, false},
		{"test-if-true", func(j map[string]any) { asMap(j["test"])["if"] = true }, false},
		{"transcoder-if", func(j map[string]any) { asMap(j["transcoder-arm64"])["if"] = "${{ always() }}" }, false},
		{"coverage-if-other", func(j map[string]any) { asMap(j["coverage"])["if"] = "${{ inputs.release != true }}" }, false},
		{"coverage-no-if", func(j map[string]any) { delete(asMap(j["coverage"]), "if") }, false},
		{"coverage-missing", func(j map[string]any) { delete(j, "coverage") }, false},
		{"needs-coverage", func(j map[string]any) { asMap(j["test"])["needs"] = "coverage" }, false},
		{"needs-coverage-list", func(j map[string]any) {
			asMap(j["test"])["needs"] = []any{"transcoder-amd64", "coverage"}
		}, false},
		{"needs-map", func(j map[string]any) { asMap(j["test"])["needs"] = map[string]any{"coverage": nil} }, false},
		{"step-if-event", func(j map[string]any) {
			stepNamed(j, "transcoder-amd64", "Tar the bundle")["if"] = "github.event_name == 'pull_request'"
		}, false},
		{"step-if-event-arm64", func(j map[string]any) {
			stepNamed(j, "transcoder-arm64", "Tar the bundle")["if"] = "${{ github.event_name != 'workflow_call' }}"
		}, false},
		{"step-if-inputs", func(j map[string]any) {
			stepNamed(j, "transcoder-arm64", "Bundle ostranscoder")["if"] = "${{ !inputs.release }}"
		}, false},
		{"transcoder-missing", func(j map[string]any) { delete(j, "transcoder-arm64") }, false},
	} {
		t.Run("fixture/"+c.name, func(t *testing.T) {
			doc := parseWorkflow(t, "ci.yml", ci.text).doc
			c.edit(asMap(doc["jobs"]))
			errs := ciCoverageErrors(doc)
			if c.ok && len(errs) != 0 {
				t.Errorf("refused:\n%s", strings.Join(errs, "\n"))
			}
			if !c.ok && len(errs) == 0 {
				t.Error("accepted")
			}
		})
	}
}

// stepNamed is the step of jobs[job] named name, or nil when there is none.
func stepNamed(jobs map[string]any, job, name string) map[string]any {
	list, _ := asMap(jobs[job])["steps"].([]any)
	for _, st := range list {
		if m := asMap(st); m != nil && m["name"] == name {
			return m
		}
	}
	return nil
}

// TestCIStillRunsOnPullRequests: ci.yml's on.pull_request.branches is exactly [main].
func TestCIStillRunsOnPullRequests(t *testing.T) {
	ci := loadWorkflow(t, "ci.yml")
	equal(t, "ci.yml's pull_request branches", asMap(asMap(ci.doc["on"])["pull_request"])["branches"], []any{"main"})
}

// TestGate: release-gate.yml's on is exactly {pull_request: {branches: [release]}}; its one job is release-gate;
// no run string holds "${{"; the step's env has RELEASE_PR_HEAD_REF "${{ github.head_ref }}".
func TestGate(t *testing.T) {
	w := loadWorkflow(t, "release-gate.yml")
	equal(t, "release-gate.yml on", w.doc["on"], map[string]any{"pull_request": map[string]any{"branches": []any{"release"}}})
	equal(t, "release-gate.yml jobs", slices.Sorted(maps.Keys(w.jobs(t))), []string{"release-gate"})
	j := w.job(t, "release-gate")
	equal(t, "release-gate timeout-minutes", j["timeout-minutes"], 5)
	equal(t, "release-gate checkout with", stepUsing(t, "release-gate", j, "actions/checkout")["with"], map[string]any{"fetch-depth": 0, "persist-credentials": false})
	runs := runSteps(t, "release-gate", j)
	if len(runs) != 1 {
		t.Fatalf("release-gate has %d run steps, want 1", len(runs))
	}
	equal(t, "release-gate run", runs[0]["run"], "sh scripts/release/plan.sh --pr")
	equal(t, "release-gate env", runs[0]["env"], map[string]any{
		"RELEASE_PR_HEAD_REF":  "${{ github.head_ref }}",
		"RELEASE_PR_HEAD_REPO": "${{ github.event.pull_request.head.repo.full_name }}",
	})
	if n := len(steps(t, "release-gate", j)); n != 2 {
		t.Errorf("release-gate has %d steps, want 2", n)
	}
}

// TestPromoted: promoted.yml's on is {release: {types: [released]}, workflow_dispatch: {inputs: {tag: …required true}}};
// its job check has the output tag; no run string holds "${{". check runs promoted.sh alone, with the tag of the
// event or of the dispatch, and writes nothing; the only other job it may have is M6c's docs, after check.
func TestPromoted(t *testing.T) {
	w := loadWorkflow(t, "promoted.yml")
	on := asMap(w.doc["on"])
	equal(t, "promoted.yml on keys", slices.Sorted(maps.Keys(on)), []string{"release", "workflow_dispatch"})
	equal(t, "promoted.yml on.release", on["release"], map[string]any{"types": []any{"released"}})
	dispatch := asMap(on["workflow_dispatch"])
	equal(t, "promoted.yml dispatch keys", slices.Sorted(maps.Keys(dispatch)), []string{"inputs"})
	inputs := asMap(dispatch["inputs"])
	equal(t, "promoted.yml inputs", slices.Sorted(maps.Keys(inputs)), []string{"tag"})
	tag := maps.Clone(asMap(inputs["tag"]))
	if d, _ := tag["description"].(string); d == "" {
		t.Error("promoted.yml's input tag has no description")
	}
	delete(tag, "description")
	equal(t, "promoted.yml input tag", tag, map[string]any{"required": true, "type": "string"})

	for name, j := range w.jobs(t) {
		if name != "check" && name != "docs" {
			t.Errorf("promoted.yml has a job %s: only check and M6c's docs belong here", name)
		}
		if needs := asMap(j)["needs"]; name == "docs" && !reflect.DeepEqual(needs, "check") && !reflect.DeepEqual(needs, []any{"check"}) {
			t.Errorf("promoted.yml's docs needs %#v, want check", needs)
		}
	}
	j := w.job(t, "check")
	if _, ok := j["if"]; ok {
		t.Error("promoted.yml's check has an if")
	}
	if _, ok := j["needs"]; ok {
		t.Error("promoted.yml's check has needs")
	}
	equal(t, "check timeout-minutes", j["timeout-minutes"], 5)
	equal(t, "check outputs", j["outputs"], map[string]any{"tag": "${{ steps.check.outputs.tag }}"})
	equal(t, "check checkout with", stepUsing(t, "check", j, "actions/checkout")["with"], map[string]any{"sparse-checkout": "scripts/release", "persist-credentials": false})
	runs := runSteps(t, "check", j)
	if len(runs) != 1 {
		t.Fatalf("check has %d run steps, want 1", len(runs))
	}
	equal(t, "check step id", runs[0]["id"], "check")
	equal(t, "check run", runs[0]["run"], `sh scripts/release/promoted.sh >> "$GITHUB_OUTPUT"`)
	equal(t, "check env", runs[0]["env"], map[string]any{
		"GH_TOKEN": token,
		"GH_REPO":  repository,
		"TAG":      "${{ github.event.release.tag_name || inputs.tag }}",
	})
	if n := len(steps(t, "check", j)); n != 2 {
		t.Errorf("check has %d steps, want 2", n)
	}
	for jn, jj := range w.jobs(t) {
		for i, s := range steps(t, "promoted.yml "+jn, asMap(jj)) {
			if run, _ := s["run"].(string); strings.Contains(run, "${{") {
				t.Errorf("promoted.yml job %s step %d: an expression inside the run script", jn, i)
			}
		}
	}
}
