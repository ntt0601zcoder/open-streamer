package soak_test

import (
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// boundCases11o are the cases of the bounds that Task 11o files.
func boundCases11o() []boundCase {
	return []boundCase{
		// The median of whole numbers is a multiple of a half, so half a
		// goroutine is the step below the bound.
		{Bound: "op-leak", Run: joLeakCase(100, 1, 0.5)},
		{Bound: "op-leak", Case: "units", Run: func(t *testing.T, under bool) []soak.Finding {
			if under {
				return joLeakCase(99, 1, 1)(t, false)
			}
			return joLeakCase(100, 1, 1)(t, false)
		}},
	}
}

// joLeakCase is a judge that read n operations, each of which leaves some
// goroutines.
func joLeakCase(n int, reach, below float64) func(*testing.T, bool) []soak.Finding {
	return func(_ *testing.T, under bool) []soak.Finding {
		leaves := reach
		if under {
			leaves = below
		}
		j := soak.NewJudge(plan)
		feedStart(j, t0)
		soak.ForTestJoLeak(n, leaves, t0, func(r soak.Record) { feedRecords(j, r) })
		return j.Findings()
	}
}
