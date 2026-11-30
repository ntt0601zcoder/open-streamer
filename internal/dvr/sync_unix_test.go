//go:build unix

package dvr

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSyncDir(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, syncDir(dir))
	require.NoError(t, osFiles.SyncDir(dir))
	assert.Error(t, syncDir(filepath.Join(dir, "missing")))
}
