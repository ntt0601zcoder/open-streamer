package soak

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEvidenceMachines(t *testing.T) {
	require.Empty(t, evidenceMachines(plan), "the lane has written no machine yet")
}
