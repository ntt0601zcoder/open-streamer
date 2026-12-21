//go:build libav

package native

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/asticode/go-astiav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lockedBuffer is a bytes.Buffer safe for the log callback, which may run
// on any thread.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// logTo makes the log callback write to a buffer, at libav level warning, until
// the test ends. The test must not be parallel.
func logTo(t *testing.T) *lockedBuffer {
	t.Helper()
	var b lockedBuffer
	t.Cleanup(setLogOut(&b))
	old := astiav.GetLogLevel()
	astiav.SetLogLevel(astiav.LogLevelWarning)
	t.Cleanup(func() { astiav.SetLogLevel(old) })
	return &b
}

// x265Context allocates a libx265 encoder context at 320×240, freed when
// the test ends unless it was opened and freed by a failed open.
func x265Context(t *testing.T) (*astiav.CodecContext, *astiav.Codec) {
	t.Helper()
	codec := astiav.FindEncoderByName("libx265")
	require.NotNil(t, codec)
	cc := astiav.AllocCodecContext(codec)
	require.NotNil(t, cc)
	cc.SetWidth(320)
	cc.SetHeight(240)
	cc.SetPixelFormat(astiav.PixelFormatYuv420P)
	cc.SetTimeBase(timeBase)
	cc.SetFramerate(astiav.NewRational(25, 1))
	t.Cleanup(cc.Free)
	return cc, codec
}

// x265Open opens cc with params as its x265-params.
func x265Open(cc *astiav.CodecContext, codec *astiav.Codec, params string) error {
	d := astiav.NewDictionary()
	defer d.Free()
	if err := d.Set("x265-params", params, 0); err != nil {
		return err
	}
	return cc.Open(codec, d)
}

// TestLogCallbackFormat: the callback, installed without a main (through
// captureOpen's sync.Once), writes each message as libav's own callback
// does, "[<item name> @ <ptr>] " before the text, without folding a
// repeated message; nothing below the level SetLogLevel allows; no prefix
// without a context, nor after a message that did not end its line.
func TestLogCallbackFormat(t *testing.T) {
	cc, _ := x265Context(t)
	_, err := captureOpen(cc, func() error { return nil })
	require.NoError(t, err)
	out := logTo(t)

	astiav.Log(cc, astiav.LogLevelWarning, "%s", "a line\n")
	astiav.Log(cc, astiav.LogLevelWarning, "%s", "a line\n")
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	require.Len(t, lines, 2, out.String())
	re := regexp.MustCompile(`^\[libx265 @ 0x[0-9a-f]+\] a line$`)
	for _, l := range lines {
		assert.Regexp(t, re, l)
	}
	assert.NotContains(t, out.String(), "repeated")

	n := len(out.String())
	astiav.Log(cc, astiav.LogLevelInfo, "%s", "an info line\n")
	assert.Len(t, out.String(), n, "nothing below the level")

	astiav.Log(nil, astiav.LogLevelWarning, "%s", "a line\n")
	assert.Equal(t, "a line\n", out.String()[n:])

	n = len(out.String())
	astiav.Log(cc, astiav.LogLevelWarning, "%s", "part ")
	astiav.Log(cc, astiav.LogLevelWarning, "%s", "end\n")
	assert.Regexp(t, `^\[libx265 @ 0x[0-9a-f]+\] part end\n$`, out.String()[n:])
}

// TestCaptureByContext: a capture keeps the warnings of its own encoder's
// context only. Two libx265 opens one after the other, the second with a
// bad x265-params entry: the first captures no refusal, the second only
// its own line, not a decoder's warning logged during it.
func TestCaptureByContext(t *testing.T) {
	logTo(t)
	params := fmt.Sprintf(x265Params, defaultGOP)
	dec := astiav.AllocCodecContext(astiav.FindDecoder(astiav.CodecIDH264))
	require.NotNil(t, dec)
	defer dec.Free()

	good, codec := x265Context(t)
	lines, err := captureOpen(good, func() error { return x265Open(good, codec, params) })
	require.NoError(t, err)
	for _, l := range lines {
		assert.False(t, optionRefused(l), l)
	}

	bad, codec := x265Context(t)
	lines, err = captureOpen(bad, func() error {
		astiav.Log(dec, astiav.LogLevelWarning, "%s", "a decoder warning\n")
		return x265Open(bad, codec, params+":bogus=1")
	})
	require.NoError(t, err, "libx265 only warns")
	assert.Contains(t, lines, "Unknown option: bogus.")
	assert.NotContains(t, lines, "a decoder warning")
	for _, l := range lines {
		assert.NotContains(t, l, "\n")
	}

	// A line still open when the open returns is kept.
	other, _ := x265Context(t)
	lines, err = captureOpen(other, func() error {
		astiav.Log(other, astiav.LogLevelError, "%s", "no end")
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"no end"}, lines)
}
