package media

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFrameSize(t *testing.T) {
	assert.Zero(t, Frame{}.Size())
	assert.Equal(t, 7, Frame{Data: [][]byte{make([]byte, 3), nil, make([]byte, 4)}}.Size())
}
