package docsite

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestReleases: of a list of names, the release tags, newest first. osdocs versions lists the
// directories of a published tree with it, so the list is in the order of the version menu.
func TestReleases(t *testing.T) {
	names := []string{
		"v2.0.0", "dev", "v2.1.0-rc.1", "latest", "v2.1.0", "assets", "v2.1", "vfoo", "V2.0.0", "v2.0.0/", "", "v10.0.0", "unreleased",
	}
	kept := append([]string(nil), names...)
	require.Equal(t, []string{"v10.0.0", "v2.1.0", "v2.1.0-rc.1", "v2.0.0"}, Releases(names))
	require.Equal(t, kept, names, "the caller's list is left as it was")
	require.Empty(t, Releases(nil))
	require.Empty(t, Releases([]string{"dev", "latest"}))
}
