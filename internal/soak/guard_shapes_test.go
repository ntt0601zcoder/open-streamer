package soak

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGuardShapesStub(t *testing.T) {
	require.Nil(t, guardShapes([]byte("/var/lib/openstreamer/dvr"), InstallLayout().Paths(), true), "no shape is written yet")
}
