package ingest

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDevSeam pins ParseDev to Parse for every URL that is no local file form, error for error; the file forms
// ParseDev accepts, Parse refuses (R-V6, R-V7), and OpenDev reads one.
func TestDevSeam(t *testing.T) {
	p := fixtureAbs(t, "h264_aac.ts")
	for _, u := range []string{p, "file://" + p + "?loop=1&pace=0", "file:" + p + "?x=://", "file:" + p + "#://", "FILE:" + p + "?a=://b"} {
		_, err := ParseDev(u)
		require.NoError(t, err, u)
		_, err = Parse(u)
		require.ErrorIs(t, err, ErrFileInput, u)
	}
	for _, u := range []string{"udp://:5000", "ftp://x", "m://a.ts", "m://a?b", "http://[::1", ""} {
		want, wantErr := Parse(u)
		got, gotErr := ParseDev(u)
		assert.Equal(t, want, got, u)
		if wantErr == nil {
			assert.NoError(t, gotErr, u)
		} else {
			require.Error(t, gotErr, u)
			assert.Equal(t, wantErr.Error(), gotErr.Error(), u)
		}
	}

	r, err := OpenDev(context.Background(), Input{URL: p}, Env{})
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Close()) }()
	assert.Equal(t, Spec{Pace: true}, r.Spec())
	frames := 0
	for {
		_, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		frames++
	}
	assert.Positive(t, frames)
}
