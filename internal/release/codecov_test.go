package release

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestCodecovSettings: Codecov shows the number CI enforces. Its settings leave out the paths .testcoverage.yml
// excludes, and no other; they strip go.mod's module path from the profile's file names; and the workflow that
// uploads the profile asks for the artifact ci.yml's coverage job keeps.
func TestCodecovSettings(t *testing.T) {
	var cc struct {
		Fixes  []string `yaml:"fixes"`
		Ignore []string `yaml:"ignore"`
	}
	if err := yaml.Unmarshal([]byte(readText(t, "../../codecov.yml")), &cc); err != nil {
		t.Fatalf("codecov.yml: %v", err)
	}
	var tc struct {
		Exclude struct {
			Paths []string `yaml:"paths"`
		} `yaml:"exclude"`
	}
	if err := yaml.Unmarshal([]byte(readText(t, "../../.testcoverage.yml")), &tc); err != nil {
		t.Fatalf(".testcoverage.yml: %v", err)
	}
	if len(tc.Exclude.Paths) == 0 {
		t.Fatal(".testcoverage.yml excludes no path")
	}
	equal(t, "codecov.yml ignore", cc.Ignore, tc.Exclude.Paths)

	first, _, _ := strings.Cut(readText(t, "../../go.mod"), "\n")
	module, ok := strings.CutPrefix(first, "module ")
	if !ok {
		t.Fatalf("go.mod opens with %q, want the module line", first)
	}
	equal(t, "codecov.yml fixes", cc.Fixes, []string{module + "/::"})

	const artifact = "total-coverage"
	var kept bool
	steps, _ := loadWorkflow(t, "ci.yml").job(t, "coverage")["steps"].([]any)
	for _, s := range steps {
		kept = kept || asMap(asMap(s)["with"])["name"] == artifact
	}
	if !kept {
		t.Errorf("ci.yml's coverage job keeps no artifact %s", artifact)
	}
	if !strings.Contains(loadWorkflow(t, "codecov.yml").text, "artifacts?name="+artifact+"&") {
		t.Errorf("the workflow codecov.yml does not ask for the artifact %s", artifact)
	}
}
