package release

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

const (
	versionPath   = "../../VERSION"
	platformsPath = "../../scripts/release/platforms.txt"
	// platformCount is the number of targets of `go tool dist list` that
	// build the server with CGO_ENABLED=0 (the plan's R-RL7).
	platformCount = 37
)

var (
	versionRE      = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	platformNameRE = regexp.MustCompile(`^[a-z0-9]+-[a-z0-9]+$`)
	platformVarRE  = regexp.MustCompile(`^GO[A-Z0-9]+=[a-z0-9]+$`)
)

// platform is one line of platforms.txt.
type platform struct {
	line   string
	fields []string
}

func readPlatforms(t *testing.T) []platform {
	t.Helper()
	b, err := os.ReadFile(platformsPath)
	if err != nil {
		t.Fatalf("read platforms.txt: %v", err)
	}
	if len(b) == 0 || b[len(b)-1] != '\n' {
		t.Fatalf("platforms.txt must end with a newline")
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	out := make([]platform, 0, len(lines))
	for i, line := range lines {
		if line != strings.Join(strings.Fields(line), " ") {
			t.Errorf("line %d %q: fields must be separated by one space, with no leading or trailing blank", i+1, line)
		}
		out = append(out, platform{line: line, fields: strings.Fields(line)})
	}
	return out
}

// TestVersionFile: ../../VERSION is exactly one line that matches
// ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ followed by one "\n", and nothing else.
func TestVersionFile(t *testing.T) {
	b, err := os.ReadFile(versionPath)
	if err != nil {
		t.Fatalf("read VERSION: %v", err)
	}
	if bytes.Count(b, []byte("\n")) != 1 || b[len(b)-1] != '\n' {
		t.Fatalf("VERSION must be exactly one line ending in one newline, got %q", b)
	}
	if v := string(b[:len(b)-1]); !versionRE.MatchString(v) {
		t.Fatalf("VERSION %q is not vMAJOR.MINOR.PATCH", v)
	}
}

// TestPlatformsFile: every line of ../../scripts/release/platforms.txt has 3 or 4 fields; the names are unique,
// sorted bytewise and match ^[a-z0-9]+-[a-z0-9]+$; a fourth field matches ^GO[A-Z0-9]+=[a-z0-9]+$;
// "linux-amd64 linux amd64" and "linux-arm64 linux arm64" are present (the transcoder's platforms);
// "linux-armv6 linux arm GOARM=6" is present; there are 37 lines.
func TestPlatformsFile(t *testing.T) {
	ps := readPlatforms(t)
	if len(ps) != platformCount {
		t.Errorf("platforms.txt has %d lines, want %d", len(ps), platformCount)
	}
	seen := map[string]bool{}
	lines := map[string]bool{}
	targets := map[string]bool{}
	prev := ""
	for i, p := range ps {
		lines[p.line] = true
		if n := len(p.fields); n != 3 && n != 4 {
			t.Errorf("line %d %q: %d fields, want 3 or 4", i+1, p.line, n)
			continue
		}
		name := p.fields[0]
		if !platformNameRE.MatchString(name) {
			t.Errorf("line %d: name %q does not match %s", i+1, name, platformNameRE)
		}
		if seen[name] {
			t.Errorf("line %d: name %q is listed twice", i+1, name)
		}
		seen[name] = true
		if i > 0 && name <= prev {
			t.Errorf("line %d: name %q is not after %q bytewise", i+1, name, prev)
		}
		prev = name
		if len(p.fields) == 4 && !platformVarRE.MatchString(p.fields[3]) {
			t.Errorf("line %d: fourth field %q does not match %s", i+1, p.fields[3], platformVarRE)
		}
		// The name is the target, GOOS-GOARCH; a line with a fourth field
		// (linux-armv6) names its variant after the target instead.
		if target := p.fields[1] + "-" + p.fields[2]; len(p.fields) == 3 && name != target {
			t.Errorf("line %d: name %q is not its target %q", i+1, name, target)
		} else if len(p.fields) == 4 && (!strings.HasPrefix(name, target) || name == target) {
			t.Errorf("line %d: name %q is not its target %q and a variant", i+1, name, target)
		}
		target := strings.Join(p.fields[1:], " ")
		if targets[target] {
			t.Errorf("line %d: target %q is listed twice", i+1, target)
		}
		targets[target] = true
	}
	for _, want := range []string{
		"linux-amd64 linux amd64",
		"linux-arm64 linux arm64",
		"linux-armv6 linux arm GOARM=6",
	} {
		if !lines[want] {
			t.Errorf("platforms.txt lacks the line %q", want)
		}
	}
}

// TestPlatformsAreGoTargets: every GOOS/GOARCH pair is printed by `go tool dist list`
// (skipped with a reason when the go command is not on PATH).
func TestPlatformsAreGoTargets(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("the go command is not on PATH, so go tool dist list cannot be read")
	}
	out, err := exec.CommandContext(t.Context(), gobin, "tool", "dist", "list").Output()
	if err != nil {
		t.Fatalf("go tool dist list: %v", err)
	}
	targets := map[string]bool{}
	for _, l := range strings.Fields(string(out)) {
		targets[l] = true
	}
	for _, p := range readPlatforms(t) {
		if len(p.fields) < 3 {
			continue
		}
		if pair := p.fields[1] + "/" + p.fields[2]; !targets[pair] {
			t.Errorf("%s: %s is not a target of go tool dist list", p.fields[0], pair)
		}
	}
}
