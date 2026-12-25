package ingest

import (
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// TestSchemesReserved pins R-V3: a scheme parse knows (Schemes: those it accepts, and file, which it refuses and
// ParseDev accepts) can never name a mount, in any case, so adding one to parse without reserving it fails here.
func TestSchemesReserved(t *testing.T) {
	s := Schemes()
	require.NotEmpty(t, s)
	assert.True(t, sort.StringsAreSorted(s), "sorted")
	for _, scheme := range s {
		assert.Equal(t, strings.ToLower(scheme), scheme, "lower case")
		base, _ := splitScheme(scheme)
		_, reserved := slices.BinarySearch(vod.Reserved, base)
		assert.True(t, reserved, "%s is not in vod.Reserved", base)
		// publish:// names no peer and no file, and parses only as exactly "publish://": nothing follows it for
		// URL's rules to hide, so it is the one scheme shown as written.
		if scheme == schemePublish {
			assert.False(t, redact.NetworkScheme(scheme))
			assert.Equal(t, publishURL, Redact(publishURL))
			continue
		}
		assert.True(t, redact.NetworkScheme(scheme), "%s is no redact.NetworkScheme", scheme)
		p, _ := parse(scheme + "://h/x.ts")
		assert.Empty(t, p.vod, "%s took the VOD branch", scheme)
		p, _ = parse(strings.ToUpper(scheme) + "://h/x.ts")
		assert.Empty(t, p.vod, "%s took the VOD branch", strings.ToUpper(scheme))
	}
	// Each listed scheme is one parse's switch handles: written alone, it parses, or fails with something other
	// than "unsupported scheme". (A scheme the switch handles that Schemes does not list is not found here.)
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
