package soak

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// requirePending asserts that each call reaches a stub: it panics with
// errPending, and never returns a zero value that a caller could take for an
// answer. This file goes with pending.go.
func requirePending(t *testing.T, calls map[string]func()) {
	t.Helper()
	for name, call := range calls {
		require.PanicsWithValue(t, errPending, call, name)
	}
}
