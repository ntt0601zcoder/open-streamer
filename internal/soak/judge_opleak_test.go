package soak

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpLeakMachines(t *testing.T) {
	require.Empty(t, opLeakMachines(plan), "the lane has written no machine yet")
}
