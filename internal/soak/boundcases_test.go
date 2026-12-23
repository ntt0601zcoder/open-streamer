package soak_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
)

// boundCase proves that a bound of the table is filed by a rule.
type boundCase struct {
	Bound string
	// Case tells the cases of one bound apart: a counter's name, a source.
	Case string
	// Run makes the smallest input that files the bound at its lowest level,
	// or with under the same input one step below it, and returns the
	// findings of a judge, or of the verdict, that read it. nil: the lane has
	// not written it yet.
	Run func(t *testing.T, under bool) []soak.Finding
}

// boundCases are all the cases, by the lane that owns the bounds. Each
// lane's are in its own bounds_<lane>_test.go.
func boundCases() map[string][]boundCase {
	return map[string][]boundCase{
		"11a": boundCases11a(),
		"11g": boundCases11g(),
		"11r": boundCases11r(),
		"11o": boundCases11o(),
		"11k": boundCases11k(),
		"11c": boundCases11c(),
	}
}

// pendingCases stand for the cases that a lane still has to write.
func pendingCases(bounds ...string) []boundCase {
	out := make([]boundCase, 0, len(bounds))
	for _, id := range bounds {
		out = append(out, boundCase{Bound: id, Case: "pending"})
	}
	return out
}

// lowestLevel is the severity that a bound files first: S2, or S1 when the
// table gives no S2 or the same value for both.
func lowestLevel(b soak.Bound) soak.Severity {
	if b.S2 == 0 || b.S2 == b.S1 {
		return soak.S1
	}
	return soak.S2
}

// caseProblems are what is wrong with the findings of a case: those of the
// input that reaches the bound, and those of the input under it. Findings of
// other bounds are not looked at: other machines read the same input.
func caseProblems(bound string, reached, under []soak.Finding) []string {
	b, ok := soak.BoundByID(bound)
	if !ok {
		return []string{"no such bound"}
	}
	var problems []string
	filed := 0
	for _, f := range reached {
		if f.Bound != bound {
			continue
		}
		filed++
		if want := lowestLevel(b); f.Severity != want {
			problems = append(problems, fmt.Sprintf("filed %s, want %s", f.Severity, want))
		}
	}
	if filed == 0 {
		problems = append(problems, "not filed")
	}
	for _, f := range under {
		if f.Bound == bound {
			problems = append(problems, fmt.Sprintf("filed %s one step below the bound", f.Severity))
		}
	}
	return problems
}

func TestBoundCasesCoverTable(t *testing.T) {
	lanesOf := map[string][]string{} // a bound's lanes
	seen := map[[2]string]bool{}
	for lane, cases := range boundCases() {
		for _, c := range cases {
			key := [2]string{c.Bound, c.Case}
			require.False(t, seen[key], "the case %v comes twice", key)
			seen[key] = true
			if !slices.Contains(lanesOf[c.Bound], lane) {
				lanesOf[c.Bound] = append(lanesOf[c.Bound], lane)
			}
		}
	}
	bounds := soak.Bounds()
	table := make([]string, 0, len(bounds))
	for _, b := range bounds {
		table = append(table, b.ID)
	}
	require.Equal(t, table, slices.Sorted(maps.Keys(lanesOf)))
	for bound, lanes := range lanesOf {
		if bound != "secret" { // from the records in 11r, from the measure in 11c
			require.Len(t, lanes, 1, "the lanes of %s", bound)
		}
	}
}

func TestEveryBoundFiles(t *testing.T) {
	for lane, cases := range boundCases() {
		for _, c := range cases {
			t.Run(lane+"/"+c.Bound+"/"+c.Case, func(t *testing.T) {
				if c.Run == nil {
					t.Skip("the lane has not written it yet")
				}
				require.Empty(t, caseProblems(c.Bound, c.Run(t, false), c.Run(t, true)))
			})
		}
	}
}

func TestCaseProblems(t *testing.T) {
	of := func(bound string, sev soak.Severity) []soak.Finding {
		return []soak.Finding{{Bound: "rss", Severity: soak.S1}, {Bound: bound, Severity: sev}}
	}
	other := of("fds", soak.S1)
	require.Empty(t, caseProblems("stall", of("stall", soak.S2), other))
	require.Empty(t, caseProblems("secret", of("secret", soak.S1), nil))
	require.Empty(t, caseProblems("conform-persist", of("conform-persist", soak.S1), nil))
	require.Empty(t, caseProblems("trend-days", of("trend-days", soak.S1), nil))
	require.Equal(t, []string{"not filed"}, caseProblems("stall", other, nil))
	require.Equal(t, []string{"filed S1, want S2"}, caseProblems("stall", of("stall", soak.S1), nil))
	require.Equal(t, []string{"filed S2 one step below the bound"}, caseProblems("stall", of("stall", soak.S2), of("stall", soak.S2)))
	require.Equal(t, []string{"no such bound"}, caseProblems("stalls", nil, nil))
}
