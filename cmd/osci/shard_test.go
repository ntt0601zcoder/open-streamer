package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listing is what go test -list prints for the tests names.
func listing(names ...string) string {
	return strings.Join(append(slices.Clone(names), "ok  \texample.com/m/internal/e2e\t0.007s"), "\n") + "\n"
}

func TestParseShard(t *testing.T) {
	for name, want := range map[string]shard{
		"packages-1-of-1": {set: "packages", index: 1, total: 1},
		"packages-2-of-2": {set: "packages", index: 2, total: 2},
		"soak-1-of-1":     {set: "soak", index: 1, total: 1},
		"e2e-3-of-4":      {set: "e2e", index: 3, total: 4},
		"e2e-12-of-100":   {set: "e2e", index: 12, total: 100},
	} {
		got, ok := parseShard(name)
		require.True(t, ok, name)
		assert.Equal(t, want, got, name)
		assert.Equal(t, name, got.String())
	}
	for _, name := range []string{
		"", "e2e", "packages", "package-1-of-1", "packages-3-of-2", "e2e-0-of-4", "e2e-5-of-4", "e2e-1-of-0", "e2e-01-of-4", "e2e-1-of-04",
		"e2e-1/4", "e2e--1-of-4", "e2e-+1-of-4", "e2e-1-of-4x", "xe2e-1-of-4", "e2e-1-of-4\n", "e2e-1-of-1000",
	} {
		_, ok := parseShard(name)
		assert.False(t, ok, "%q", name)
	}
}

// Every name that go test -run selects is taken, Examples and fuzz targets
// included, whose seeds run as tests. Benchmarks run only under -bench.
func TestParseTests(t *testing.T) {
	got, err := parseTests(listing("TestB", "TestA", "Test", "Test_x", "BenchmarkA", "FuzzSeeds", "Example", "ExampleT_m", "TestÉ"))
	require.NoError(t, err)
	assert.Equal(t, []string{"TestB", "TestA", "Test", "Test_x", "FuzzSeeds", "Example", "ExampleT_m", "TestÉ"}, got)

	for name, out := range map[string]string{
		"empty output":            "",
		"cut short":               "TestA\nTestB\n",
		"no test":                 listing("BenchmarkA"),
		"no test files":           "?   \texample.com/m/internal/e2e\t[no test files]\n",
		"a line that is no name":  listing("TestA", "a message of TestMain"),
		"a name of another shape": listing("TestA", "Test(A|B)"),
		"a failure":               "TestA\nFAIL\texample.com/m/internal/e2e\t0.007s\n",
		"a test twice":            listing("TestA", "TestA"),
		"two packages":            listing("TestA") + listing("TestB"),
	} {
		_, err := parseTests(out)
		assert.Error(t, err, name)
	}
}

// For any number of shards, every test is in exactly one, none is empty, and
// their sizes differ by at most one. The patterns select what the split says,
// though names are prefixes of one another.
func TestShardsCoverEveryTestOnce(t *testing.T) {
	const most = 60
	names := make([]string, 0, most)
	for i := range most {
		names = append(names, fmt.Sprintf("Test%d", i)) // Test1 is a prefix of Test10
	}
	for n := 1; n <= most; n++ {
		tests := names[:n]
		for total := 1; total <= n; total++ {
			ran := map[string]int{}
			for index := 1; index <= total; index++ {
				mine, err := shard{index: index, total: total}.pick(tests)
				require.NoError(t, err)
				assert.GreaterOrEqual(t, len(mine), n/total)
				assert.LessOrEqual(t, len(mine), (n+total-1)/total)
				pattern, err := runPattern(mine)
				require.NoError(t, err)
				re := regexp.MustCompile(pattern)
				for _, name := range tests {
					if re.MatchString(name) {
						ran[name]++
					}
				}
			}
			require.Len(t, ran, n, "%d tests over %d shards", n, total)
			for name, times := range ran {
				require.Equal(t, 1, times, "%s of %d tests over %d shards", name, n, total)
			}
		}
	}
}

// An empty shard is an error: go test -run ” runs every test, and a pattern
// that matches nothing passes.
func TestEmptyShardRefused(t *testing.T) {
	_, err := shard{index: 3, total: 3}.pick([]string{"TestA", "TestB"})
	require.ErrorContains(t, err, "is empty")
	_, err = shard{index: 1, total: 1}.pick(nil)
	require.ErrorContains(t, err, "is empty")
	_, err = runPattern(nil)
	require.Error(t, err)
}

// Every package but internal/e2e is in one of the two sets, whatever its name
// resembles.
func TestPackagesOfSets(t *testing.T) {
	const m = "example.com/m/"
	out := ""
	for _, p := range []string{"cmd/a", "cmd/soak", "internal/e2e", "internal/e2e/sub", "internal/e2ex", "internal/soak", "internal/soak/b/c", "internal/soakx"} {
		out += m + p + "\n"
	}
	for set, want := range map[string][]string{
		"packages": {m + "cmd/a", m + "cmd/soak", m + "internal/e2e/sub", m + "internal/e2ex", m + "internal/soakx"},
		"soak":     {m + "internal/soak", m + "internal/soak/b/c"},
	} {
		got, err := packagesOf(set, out)
		require.NoError(t, err)
		assert.Equal(t, want, got, set)
	}

	// A set that is empty has no shard: were internal/soak renamed, its shard
	// would fail.
	got, err := packagesOf("soak", "example.com/m/internal/e2e\nexample.com/m/a\n")
	require.NoError(t, err)
	assert.Empty(t, got)

	for name, out := range map[string]string{
		"empty":         "",
		"no e2e":        "example.com/m/cmd/a\n",
		"e2e twice":     "a/internal/e2e\nb/internal/e2e\nb/c\n",
		"a pattern":     "example.com/m/internal/e2e\n./...\n",
		"a flag":        "example.com/m/internal/e2e\n-run=x\n",
		"a stray blank": "example.com/m/internal/e2e\nexample.com/m/a b\n",
	} {
		_, err := packagesOf("packages", out)
		assert.Error(t, err, name)
	}
}
