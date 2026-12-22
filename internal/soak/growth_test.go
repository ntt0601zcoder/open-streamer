package soak

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGrowthMachines(t *testing.T) {
	require.Empty(t, growthMachines(plan), "the lane has written no machine yet")
}
