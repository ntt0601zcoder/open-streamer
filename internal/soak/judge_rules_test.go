package soak

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRuleMachines(t *testing.T) {
	require.Empty(t, ruleMachines(plan), "the lane has written no machine yet")
}
