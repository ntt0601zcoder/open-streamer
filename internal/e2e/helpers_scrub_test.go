package e2e

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/internal/logging"
)

// Log scrubbing for every feature: what the package's test logs and
// failure messages print of text that may hold a token, a passphrase
// or a host path, and its unit test.

// consoleToken finds a token= value as the suite's noleak check does.
var consoleToken = regexp.MustCompile(`token=([^&\s"'<>#\\]*)`)

// consoleScrub hides every key of hidden, the longest first (a path inside
// another is hidden whole), and every token= value but the mask, in s.
func consoleScrub(s string, hidden map[string]string) string {
	keys := slices.SortedFunc(maps.Keys(hidden), func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, v := range keys {
		s = strings.ReplaceAll(s, v, hidden[v])
	}
	return consoleToken.ReplaceAllStringFunc(s, func(m string) string {
		if m == "token=xxxxx" {
			return m
		}
		return "token=<hidden>"
	})
}

// e2eScrub is what the package's test logs and failure messages print of
// text that may hold a play URL, a peer's log or its arguments:
// logging.Scrub, then every token= value but the mask hidden, since a peer
// also logs a request's path and query without a scheme (VLC's HTTP access,
// say), which no URL pattern matches, then every host path of the run
// (e2eHostPaths) as a placeholder. Test logs are public in CI, and a test
// token is a secret there too.
func e2eScrub(s string) string { return consoleScrub(logging.Scrub(s), e2eHostPaths()) }

// e2eShow is v as e2eScrub prints it: a string, bytes, a fmt.Stringer
// (a bytes.Buffer, say), or anything else as %v formats it (an args slice).
// A nil pointer in a Stringer is "<nil>", as %v prints it: its String
// method is not called.
func e2eShow(v any) string {
	switch x := v.(type) {
	case string:
		return e2eScrub(x)
	case []byte:
		return e2eScrub(string(x))
	case fmt.Stringer:
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return "<nil>"
		}
		return e2eScrub(x.String())
	default:
		return e2eScrub(fmt.Sprint(x))
	}
}

// e2eHostPaths are the directories whose paths e2eScrub hides, each with
// its placeholder: the repository, the temporary directory (every
// t.TempDir and the scratch directory are under it, or under /tmp), and
// the home directory, both as written and with symlinks resolved.
var e2eHostPaths = sync.OnceValue(func() map[string]string {
	out := map[string]string{"/tmp/": "<tmp>/"}
	add := func(dir, as string) {
		if dir == "" || dir == "/" {
			return
		}
		dir = filepath.Clean(dir)
		out[dir] = as
		if real, err := filepath.EvalSymlinks(dir); err == nil && real != "/" {
			out[real] = as
		}
	}
	if repo, err := filepath.Abs(filepath.Join("..", "..")); err == nil {
		add(repo, "<repo>")
	}
	add(os.TempDir(), "<tmp>")
	if home, err := os.UserHomeDir(); err == nil {
		add(home, "<home>")
	}
	return out
})

// e2eScrubErr is err as e2eScrub prints it, nil for nil: an HTTP client's
// error quotes the URL it asked for.
func e2eScrubErr(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(e2eScrub(err.Error()))
}

// e2ePathless is err without the path an *fs.PathError or *os.LinkError
// names, which may be a host path of the run, nil for nil.
func e2ePathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return fmt.Errorf("%s: %w", le.Op, le.Err)
	}
	return err
}

// e2eLogT records what a helper logs and fails with.
type e2eLogT struct{ out strings.Builder }

func (r *e2eLogT) Helper() {}

func (r *e2eLogT) Logf(format string, args ...any) {
	fmt.Fprintf(&r.out, format+"\n", args...)
}

func (r *e2eLogT) Errorf(format string, args ...any) {
	fmt.Fprintf(&r.out, format+"\n", args...)
}

// TestE2ELogScrub: a token= value, a passphrase and a userinfo password
// never reach what the package's log helpers print: e2eScrub, the VLC log
// excerpts and checkVLCLog's report, a peer log's tail, GStreamer's
// collected lines and an HTTP client's error.
func TestE2ELogScrub(t *testing.T) {
	t.Parallel()
	const (
		tok  = "SECRETTOKEN0123456789"
		pass = "SECRETPASS0123456789"
		pw   = "SECRETPW0123456789"
	)
	play := "rtmp://127.0.0.1:1/live/cam?token=" + tok
	lines := []string{
		"[0000] main input debug: `" + play + "' successfully opened",
		"[0001] http stream debug: outgoing request: GET /live/cam/hls/index.m3u8?token=" + tok + " HTTP/1.1",
		"[0002] main decoder error: cannot decode " + play,
		"[0003] access_srt error: srt://127.0.0.1:1?streamid=#!::r=live/cam?token=" + tok + ",m=request failed",
		"Input #0, flv, from 'rtmp://u:" + pw + "@127.0.0.1:1/live/cam?token=" + tok + "':",
		"srt://127.0.0.1:1?mode=caller&passphrase=" + pass + ": error",
		"ERROR: from element /GstPipeline:pipeline0/GstRTSPSrc:s: rtspsrc location=" + play,
		"WARNING: Delayed linking failed: location=" + play,
	}
	log := strings.Join(lines, "\n")
	noSecret := func(what, s string) {
		t.Helper()
		for _, v := range []string{tok, pass, pw} {
			assert.NotContains(t, s, v, "%s holds a secret", what)
		}
	}

	noSecret("e2eScrub", e2eScrub(log))
	noSecret("e2eScrub of a play URL", e2eScrub(play))
	noSecret("vlcErrors", vlcErrors(log))
	noSecret("m5c2aLast", srvLast(log, len(lines)))

	var rec e2eLogT
	checkVLCLog(&rec, "dump", strings.ReplaceAll(log, "successfully opened", "opened"), false)
	assert.NotEmpty(t, rec.out.String(), "checkVLCLog reports the failure")
	noSecret("checkVLCLog", rec.out.String())

	res := gstResult{start: time.Now(), times: map[string][]time.Time{}}
	for _, l := range lines {
		res.add(l)
	}
	assert.NotEmpty(t, res.errLines)
	assert.NotEmpty(t, res.linkLines)
	noSecret("GStreamer's lines", strings.Join(res.errLines, "\n")+strings.Join(res.linkLines, "\n"))
	noSecret("GStreamer's check", res.check().Error())

	err := e2eScrubErr(fmt.Errorf("Get %q: EOF", "http://127.0.0.1:1/live/cam/hls/index.m3u8?token="+tok))
	noSecret("an HTTP client's error", err.Error())
	assert.NoError(t, e2eScrubErr(nil))

	for _, dir := range []string{t.TempDir(), e2eFixtures(), e2eScratch()} {
		shown := e2eShow([]string{"-ca_file", filepath.Join(dir, "ca.pem"), "-i", play})
		for p := range e2eHostPaths() {
			assert.NotContains(t, shown, p, "e2eShow hides a host path")
		}
		noSecret("e2eShow of an args slice", shown)
	}
	var buf strings.Builder
	buf.WriteString(log)
	noSecret("e2eShow of a Stringer", e2eShow(&buf))
	noSecret("e2eShow of bytes", e2eShow([]byte(log)))
	var none *strings.Builder
	assert.Equal(t, "<nil>", e2eShow(none), "a nil pointer in a Stringer")
	assert.Equal(t, "<nil>", e2eShow(nil))
	// A body that holds a token: an MPD's templates, a redirect's link.
	noSecret("e2eShow of an MPD", e2eShow([]byte(`<SegmentTemplate media="v-$Number$.m4s?token=`+tok+`" initialization="init.mp4?token=`+tok+`"/>`)))
	noSecret("e2eShow of a 302's body", e2eShow([]byte(`<a href="/live/cam/dvr/index.m3u8?from=1&amp;dur=2&amp;token=`+tok+`">Found</a>.`)))
	noSecret("m5c2aLine", srvLine(log, "Input #0"))

	_, err = os.Stat(t.TempDir() + "/none")
	err = e2ePathless(err)
	assert.ErrorIs(t, err, fs.ErrNotExist)
	assert.NotContains(t, err.Error(), "/", "e2ePathless drops the path")
	assert.NoError(t, e2ePathless(nil))
}
