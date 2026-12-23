package soak

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckMachines(t *testing.T) {
	require.Empty(t, checkMachines(plan), "the lane has written no machine yet")
}
