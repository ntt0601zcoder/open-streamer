package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// From the module's root: e2ePackage is the package split by test name, and
// soakPackage the one that is a set together with the packages below it.
const (
	e2ePackage  = "internal/e2e"
	soakPackage = "internal/soak"
)

// The three sets the suite is made of, each split into shards of its own.
// The soak's packages take as long as all the others together, and most of
// that is computing: beside them, a test that keeps real time would run late.
const (
	setPackages = "packages" // every package of no other set
	setSoak     = "soak"     // soakPackage and the packages below it
	setE2E      = "e2e"      // the tests of e2ePackage
)

// shard is part index, from 1, of the total parts of a set.
type shard struct {
	set          string
	index, total int
}

var shardRE = regexp.MustCompile(`^(packages|soak|e2e)-([1-9][0-9]{0,2})-of-([1-9][0-9]{0,2})$`)

// String is the shard's name, which parseShard reads.
func (s shard) String() string { return fmt.Sprintf("%s-%d-of-%d", s.set, s.index, s.total) }

// parseShard reads a shard's name: "packages-I-of-N", "soak-I-of-N" or
// "e2e-I-of-N", with I from 1 to N.
func parseShard(name string) (shard, bool) {
	m := shardRE.FindStringSubmatch(name)
	if m == nil {
		return shard{}, false
	}
	// The pattern leaves at most three digits.
	index, _ := strconv.Atoi(m[2])
	total, _ := strconv.Atoi(m[3])
	return shard{set: m[1], index: index, total: total}, index <= total
}

// pick returns the shard's part of its set, tests or packages: every total-th
// one of the list, starting at the index-th. go test -list prints the tests in
// the order of their files, so the tests of a slow feature, which stand
// together, are dealt out evenly. An empty shard is an error: the set has
// fewer members than shards.
func (s shard) pick(all []string) ([]string, error) {
	mine := make([]string, 0, len(all)/s.total+1)
	for i := s.index - 1; i < len(all); i += s.total {
		mine = append(mine, all[i])
	}
	if len(mine) == 0 {
		return nil, fmt.Errorf("the shard is empty: %d shards for %d", s.total, len(all))
	}
	return mine, nil
}

// runPattern is the -run pattern that selects exactly tests. It refuses an
// empty list, whose pattern would be no selection.
func runPattern(tests []string) (string, error) {
	if len(tests) == 0 {
		return "", errors.New("no test to select")
	}
	return "^(" + strings.Join(tests, "|") + ")$", nil
}

var (
	// listedRE is a name that go test -list prints. It holds no character
	// that means anything in a pattern.
	listedRE = regexp.MustCompile(`^(Test|Fuzz|Example|Benchmark)[\p{L}\p{N}_]*$`)
	// listedOKRE is the line that ends the listing of a package.
	listedOKRE = regexp.MustCompile(`^ok\s+\S+\s+\S+$`)
)

// parseTests reads what go test -list prints for one package and returns the
// names that -run selects: tests, Examples and fuzz targets, whose seeds run
// as tests. A Benchmark runs only under -bench, so it is left out. Anything
// else in the output is an error, as are a listing without its last line, one
// without a test and one that names a test twice: a test that is lost here is
// run by no shard.
func parseTests(out string) ([]string, error) {
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	last := len(lines) - 1
	if !listedOKRE.MatchString(lines[last]) {
		return nil, errors.New("the listing does not end with the package's ok line")
	}
	var tests []string
	seen := map[string]bool{}
	for i, line := range lines[:last] {
		m := listedRE.FindStringSubmatch(line)
		switch {
		case m == nil:
			return nil, fmt.Errorf("line %d of the listing is not the name of a test", i+1)
		case seen[line]:
			return nil, fmt.Errorf("the listing names %s twice", line)
		case m[1] != "Benchmark":
			tests = append(tests, line)
		}
		seen[line] = true
	}
	if len(tests) == 0 {
		return nil, errors.New("the listing names no test")
	}
	return tests, nil
}

var importPathRE = regexp.MustCompile(`^[A-Za-z0-9][\w./~-]*$`)

// packagesOf reads what go list ./... prints and returns the packages of a
// set, setPackages or setSoak. e2ePackage, which is in neither, must be one
// of those listed: were it renamed, it would run whole here.
func packagesOf(set, out string) ([]string, error) {
	pkgs := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	for i, p := range pkgs {
		if !importPathRE.MatchString(p) {
			return nil, fmt.Errorf("line %d of the listing is not an import path", i+1)
		}
	}
	all := len(pkgs)
	pkgs = slices.DeleteFunc(pkgs, func(p string) bool { return strings.HasSuffix(p, "/"+e2ePackage) })
	if all-len(pkgs) != 1 {
		return nil, fmt.Errorf("the listing has %d packages %s, want 1", all-len(pkgs), e2ePackage)
	}
	return slices.DeleteFunc(pkgs, func(p string) bool {
		return strings.Contains(p+"/", "/"+soakPackage+"/") != (set == setSoak)
	}), nil
}
