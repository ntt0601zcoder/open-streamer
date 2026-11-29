package fmp4

import "math"

// PatchSoundEntries runs the header walk of OpenFile over a whole moov box,
// rewriting its QuickTime sound descriptions in place. It returns the
// [start, end) offsets of the rewritten sample entries and the reasons of
// the tracks the walk refused.
func PatchSoundEntries(moov []byte, body int) (patched [][2]int, refused []string, err error) {
	info, err := scanMoov(moov, body)
	if err != nil {
		return nil, nil, err
	}
	for _, t := range info.traks {
		if t.reason != "" {
			refused = append(refused, t.reason)
		}
	}
	return info.patched, refused, nil
}

// CheckDepth is checkDepth, and MaxBoxDepth maxBoxDepth.
var CheckDepth = checkDepth

const MaxBoxDepth = maxBoxDepth

// CountNames is countNames, and MaxBoxNames maxBoxNames.
var CountNames = countNames

// NameCount counts the container types in b, without a limit.
func NameCount(b []byte) int { return nameCount(b, math.MaxInt-1) }

const MaxBoxNames = maxBoxNames
