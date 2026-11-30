package ingest

import (
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/internal/vod"
)

// TestSchemesReserved pins R-V3: a scheme parse accepts can never name a mount, so adding one to parse without
// reserving it fails here.
func TestSchemesReserved(t *testing.T) {
	s := Schemes()
	require.NotEmpty(t, s)
	assert.True(t, sort.StringsAreSorted(s), "sorted")
	for _, scheme := range s {
		assert.Equal(t, strings.ToLower(scheme), scheme, "lower case")
		base, _ := splitScheme(scheme)
		_, reserved := slices.BinarySearch(vod.Reserved, base)
		assert.True(t, reserved, "%s is not in vod.Reserved", base)
		assert.True(t, redact.NetworkScheme(scheme), "%s is no redact.NetworkScheme", scheme)
		p, _ := parse(scheme + "://h/x.ts")
		assert.Empty(t, p.vod, "%s took the VOD branch", scheme)
		p, _ = parse(strings.ToUpper(scheme) + "://h/x.ts")
		assert.Empty(t, p.vod, "%s took the VOD branch", strings.ToUpper(scheme))
	}
	// Every scheme parse's switch handles is listed: each one, written alone, fails with something other than
	// "unsupported scheme".
	for _, scheme := range s {
		_, err := parse(scheme + "://")
		if err != nil {
			assert.NotContains(t, err.Error(), "unsupported scheme", scheme)
		}
	}
	// Schemes returns a copy.
	s[0] = "x"
	assert.NotEqual(t, "x", Schemes()[0])
}
