package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mergeTexts merges profiles given as text and returns the merged text.
func mergeTexts(texts ...string) (string, error) {
	p := newProfile()
	for _, s := range texts {
		if err := p.add(strings.NewReader(s)); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	err := p.write(&b)
	return b.String(), err
}

func TestMergeAddsCounts(t *testing.T) {
	got, err := mergeTexts(
		"mode: atomic\nm/a.go:1.2,3.4 2 1\nm/a.go:5.2,6.4 1 0\n",
		"mode: atomic\n", // a package with no statements
		"mode: atomic\nm/b.go:1.2,3.4 7 0\nm/a.go:1.2,3.4 2 4\nm/a.go:5.2,6.4 1 0\n",
		"mode: atomic\nm/a.go:5.2,6.4 1 9\nm/a.go:5.2,6.4 1 1\n", // twice in one profile, as with -coverpkg
	)
	require.NoError(t, err)
	assert.Equal(t, "mode: atomic\nm/a.go:1.2,3.4 2 5\nm/a.go:5.2,6.4 1 10\nm/b.go:1.2,3.4 7 0\n", got)

	// One profile merges to itself.
	got, err = mergeTexts(got)
	require.NoError(t, err)
	assert.Equal(t, "mode: atomic\nm/a.go:1.2,3.4 2 5\nm/a.go:5.2,6.4 1 10\nm/b.go:1.2,3.4 7 0\n", got)
}

func TestMergeRefuses(t *testing.T) {
	const good = "mode: atomic\nm/a.go:1.2,3.4 2 1\n"
	for name, texts := range map[string][]string{
		"an empty file":                  {good, ""},
		"no mode line":                   {"m/a.go:1.2,3.4 2 1\n"},
		"another mode":                   {good, "mode: set\nm/a.go:1.2,3.4 2 1\n"},
		"a second mode line":             {good + good},
		"no block at all":                {"mode: atomic\n", "mode: atomic\n"},
		"a block of another size":        {good, "mode: atomic\nm/a.go:1.2,3.4 3 1\n"},
		"a line cut short":               {good + "m/a.go:5.2,6.4 1\n"},
		"a last line with no newline":    {good + "m/a.go:5.2,6.4 1 1"},
		"a negative count":               {good + "m/a.go:5.2,6.4 1 -1\n"},
		"a position that is not one":     {good + "m/a.go:5.2 1 1\n"},
		"a blank line":                   {good + "\n"},
		"a count beyond what Go can sum": {good, "mode: atomic\nm/a.go:1.2,3.4 2 9223372036854775807\n"},
	} {
		_, err := mergeTexts(texts...)
		assert.Error(t, err, name)
	}
}
