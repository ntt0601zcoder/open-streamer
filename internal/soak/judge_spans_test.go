package soak

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCoreMachines(t *testing.T) {
	require.Empty(t, coreMachines(plan), "the lane has written no machine yet")
}
