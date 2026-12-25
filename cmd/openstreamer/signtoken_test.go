package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

const signSecret = "sign-token-secret-0123456789abcdef"

// signConfig is configText, with the editor every config needs and no
// stream, and the given sessions section.
func signConfig(t *testing.T, sessions string) string {
	t.Helper()
	return strings.Replace(configText(editorHash(t)), "users:", sessions+"users:", 1)
}

// secretConfig writes a config holding signSecret and returns its path.
func secretConfig(t *testing.T) string {
	t.Helper()
	return writeConfig(t, signConfig(t, "sessions:\n  token_secret: \""+signSecret+"\"\n"), 0o600)
}

// signRun runs sign-token through run with the arguments.
func signRun(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(context.Background(), append([]string{"sign-token"}, args...), strings.NewReader(""), &out, &errOut, nil)
	return code, out.String(), errOut.String()
}

// signedLine checks that stdout is one line and returns it without its end.
func signedLine(t *testing.T, out string) string {
	t.Helper()
	require.True(t, strings.HasSuffix(out, "\n"), "the token ends with a newline: %q", out)
	text := strings.TrimSuffix(out, "\n")
	require.NotContains(t, text, "\n")
	require.NotEmpty(t, text)
	return text
}

// The expiry is rounded up to the second, as the API's mint does: a token
// never lives less than -ttl.
func TestSignTokenRoundsUp(t *testing.T) {
	path := secretConfig(t)
	now := time.Unix(1_800_000_000, 400*int64(time.Millisecond))
	text, err := signTokenText([]string{"-config", path, "-stream", "cam", "-ttl", "90s"}, now)
	require.NoError(t, err)
	c, err := token.Verify([]byte(signSecret), token.Play, "cam", text, now)
	require.NoError(t, err)
	assert.Equal(t, time.Unix(1_800_000_091, 0), c.Expires)
}

func TestSignToken(t *testing.T) {
	path := secretConfig(t)

	before := time.Now()
	code, out, errOut := signRun(t, "-config", path, "-stream", "cam", "-ttl", "1h")
	require.Equal(t, 0, code, errOut)
	assert.Empty(t, errOut)
	text := signedLine(t, out)
	c, err := token.Verify([]byte(signSecret), token.Play, "cam", text, time.Now())
	require.NoError(t, err)
	assert.Equal(t, token.Play, c.Action)
	assert.Equal(t, "cam", c.Stream)
	assert.Empty(t, c.ID)
	assert.WithinDuration(t, before.Add(time.Hour), c.Expires, 2*time.Second)
	_, err = token.Verify([]byte(signSecret), token.Publish, "cam", text, time.Now())
	require.ErrorIs(t, err, token.ErrSignature, "a play token does not publish")
	_, err = token.Verify([]byte(signSecret), token.Play, "cam2", text, time.Now())
	require.ErrorIs(t, err, token.ErrSignature, "a token of cam does not play cam2")

	before = time.Now()
	code, out, errOut = signRun(t, "-config", path, "-stream", "cam", "-ttl", "90s", "-id", "viewer-7", "-action", "publish")
	require.Equal(t, 0, code, errOut)
	assert.Empty(t, errOut)
	text = signedLine(t, out)
	c, err = token.Verify([]byte(signSecret), token.Publish, "cam", text, time.Now())
	require.NoError(t, err)
	assert.Equal(t, token.Publish, c.Action)
	assert.Equal(t, "viewer-7", c.ID)
	assert.WithinDuration(t, before.Add(90*time.Second), c.Expires, 2*time.Second)
	_, err = token.Verify([]byte(signSecret), token.Play, "cam", text, time.Now())
	require.ErrorIs(t, err, token.ErrSignature, "a publish token does not play")

	code, out, errOut = signRun(t, "-config", path, "-stream", "cam", "-ttl", "1m", "-action", "play")
	require.Equal(t, 0, code, errOut)
	_, err = token.Verify([]byte(signSecret), token.Play, "cam", signedLine(t, out), time.Now())
	require.NoError(t, err)

	// -h prints the subcommand's usage, and is no failure.
	code, out, errOut = signRun(t, "-h")
	assert.Equal(t, 0, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "sign-token -config FILE")
}

func TestSignTokenRefuses(t *testing.T) {
	path := secretConfig(t)
	noSecret := writeConfig(t, signConfig(t, "sessions:\n  idle_timeout_sec: 30\n"), 0o600)
	noSection := writeConfig(t, signConfig(t, ""), 0o600)
	const stream = "zebra-cam-77"

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no -config", []string{"-stream", stream, "-ttl", "1h"}, "openstreamer: sign-token: -config is required"},
		{"no secret", []string{"-config", noSecret, "-stream", stream, "-ttl", "1h"}, "openstreamer: sign-token: the config has no sessions.token_secret"},
		{"no sessions section", []string{"-config", noSection, "-stream", stream, "-ttl", "1h"}, "openstreamer: sign-token: the config has no sessions.token_secret"},
		{"no -stream", []string{"-config", path, "-ttl", "1h"}, "openstreamer: sign-token: -stream is required"},
		{"empty -stream", []string{"-config", path, "-stream", "", "-ttl", "1h"}, "openstreamer: sign-token: -stream is required"},
		{"-ttl 0", []string{"-config", path, "-stream", stream, "-ttl", "0"}, "openstreamer: sign-token: -ttl is required, a duration of at least 1s"},
		{"-ttl -1s", []string{"-config", path, "-stream", stream, "-ttl", "-1s"}, "openstreamer: sign-token: -ttl is required, a duration of at least 1s"},
		{"-ttl 500ms", []string{"-config", path, "-stream", stream, "-ttl", "500ms"}, "openstreamer: sign-token: -ttl is required, a duration of at least 1s"},
		{"no -ttl", []string{"-config", path, "-stream", stream}, "openstreamer: sign-token: -ttl is required, a duration of at least 1s"},
		{"-ttl not a duration", []string{"-config", path, "-stream", stream, "-ttl", "soon-ish"}, "openstreamer: sign-token: unknown or malformed flag"},
		{"-action x", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-action", "x-bad-action"}, "openstreamer: sign-token: -action is play or publish"},
		{"bad -id", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-id", "bad id!"}, "openstreamer: sign-token: token: sign: id is not 1 to 64 of A-Z a-z 0-9 _ -"},
		{"empty -id", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-id", ""}, "openstreamer: sign-token: -id is empty: leave it out for a token with no ID"},
		{"long -id", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-id", strings.Repeat("i", 65)}, "openstreamer: sign-token: token: sign: id is not 1 to 64 of A-Z a-z 0-9 _ -"},
		{"stream with a control byte", []string{"-config", path, "-stream", "zebra\x01cam", "-ttl", "1h"}, "openstreamer: sign-token: token: sign: stream is empty, over 255 bytes or holds a control byte"},
		{"long stream", []string{"-config", path, "-stream", strings.Repeat("z", 256), "-ttl", "1h"}, "openstreamer: sign-token: token: sign: stream is empty, over 255 bytes or holds a control byte"},
		{"unknown flag", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-secret", signSecret}, "openstreamer: sign-token: unknown or malformed flag"},
		{"extra argument", []string{"-config", path, "-stream", stream, "-ttl", "1h", "surplus-arg"}, "openstreamer: sign-token: unexpected arguments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := signRun(t, tc.args...)
			assert.Equal(t, 2, code)
			assert.Empty(t, out)
			assert.Equal(t, tc.want+"\n", errOut, "one line on stderr")
			assert.NotContains(t, errOut, signSecret)
			for _, v := range []string{path, noSecret, noSection, stream, "zebra", "-1s", "500ms", "soon-ish", "x-bad-action", "bad id!", "surplus-arg", "iiii"} {
				assert.NotContains(t, errOut, v)
			}
		})
	}
}

func TestSignTokenConfigErrors(t *testing.T) {
	// An unreadable or invalid config is one line too, with no secret.
	dir := t.TempDir()
	code, out, errOut := signRun(t, "-config", filepath.Join(dir, "missing.yaml"), "-stream", "cam", "-ttl", "1h")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.True(t, strings.HasPrefix(errOut, "openstreamer: sign-token: config: "), errOut)
	assert.Equal(t, 1, strings.Count(errOut, "\n"))
	assert.Contains(t, errOut, "the config file")
	assert.NotContains(t, errOut, dir, "a host path on stderr")

	bad := writeConfig(t, signConfig(t, "sessions:\n  token_secret: \""+signSecret+"\"\n  idle_timeout_sec: 1\n  max_token_ttl_sec: -1\n"), 0o600)
	code, out, errOut = signRun(t, "-config", bad, "-stream", "cam", "-ttl", "1h")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "sessions.idle_timeout_sec")
	assert.Contains(t, errOut, "sessions.max_token_ttl_sec")
	assert.Equal(t, 1, strings.Count(errOut, "\n"), "the config's errors are one line")
	assert.NotContains(t, errOut, signSecret)

	if runtime.GOOS != "windows" {
		open := writeConfig(t, signConfig(t, "sessions:\n  token_secret: \""+signSecret+"\"\n"), 0o644)
		code, out, errOut = signRun(t, "-config", open, "-stream", "cam", "-ttl", "1h")
		assert.Equal(t, 2, code)
		assert.Empty(t, out)
		assert.Equal(t, "openstreamer: sign-token: config: the config file must be mode 0600\n", errOut)
	}
}

func TestSignTokenAnyStreamName(t *testing.T) {
	// The config has no stream: M6.5's runtime streams are not in the file.
	path := secretConfig(t)

	for _, name := range []string{"not-in-the-config", "Live/Cam_1"} {
		code, out, errOut := signRun(t, "-config", path, "-stream", name, "-ttl", "10m")
		require.Equal(t, 0, code, errOut)
		_, err := token.Verify([]byte(signSecret), token.Play, name, signedLine(t, out), time.Now())
		require.NoError(t, err)
	}
}

// dirState is a directory's listing with each entry's size, mode and mtime.
func dirState(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	m := make(map[string]string, len(entries))
	for _, e := range entries {
		fi, err := e.Info()
		require.NoError(t, err)
		m[e.Name()] = fmt.Sprintf("%v %s %d", fi.Mode(), fi.ModTime().UTC().Format(time.RFC3339Nano), fi.Size())
	}
	return m
}

func TestSignTokenTouchesNothing(t *testing.T) {
	path := secretConfig(t)
	dir, base := filepath.Dir(path), filepath.Base(path)
	// A write in flight of a running server: Open would remove it.
	tmp := filepath.Join(dir, "."+base+".0a1b2c3d.tmp")
	inFlight := []byte("a write in flight\n")
	require.NoError(t, os.WriteFile(tmp, inFlight, 0o600))
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(path, past, past))
	before := dirState(t, dir)

	code, out, errOut := signRun(t, "-config", path, "-stream", "cam", "-ttl", "1h")
	require.Equal(t, 0, code, errOut)
	signedLine(t, out)

	got, err := os.ReadFile(tmp)
	require.NoError(t, err, "the temp file is still there")
	assert.Equal(t, inFlight, got)
	assert.Equal(t, before, dirState(t, dir), "the directory's listing is unchanged")
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.True(t, fi.ModTime().Equal(past), "the config's mtime is unchanged")
}

const policySecret = "policy-secret-0123456789abcdef"

// policyConfig writes a config with a server secret and two policies, geo
// with its own secret and open with none, and returns its path.
func policyConfig(t *testing.T) string {
	t.Helper()
	section := "sessions:\n  token_secret: \"" + signSecret + "\"\n" +
		"policies:\n  - code: geo\n    require_token: true\n    token_secret: \"" + policySecret + "\"\n  - code: open-zebra\n"
	return writeConfig(t, signConfig(t, section), 0o600)
}

func TestSignTokenPolicy(t *testing.T) {
	path := policyConfig(t)

	before := time.Now()
	code, out, errOut := signRun(t, "-config", path, "-stream", "cam1", "-ttl", "1h", "-policy", "geo")
	require.Equal(t, 0, code, errOut)
	assert.Empty(t, errOut)
	text := signedLine(t, out)
	exp, err := policy.Verify([]byte(policySecret), "cam1", text, time.Now())
	require.NoError(t, err)
	assert.WithinDuration(t, before.Add(time.Hour), exp, 2*time.Second)
	_, err = policy.Verify([]byte(signSecret), "cam1", text, time.Now())
	require.ErrorIs(t, err, policy.ErrSignature, "signed with the policy's secret, not the server's")
	_, err = policy.Verify([]byte(policySecret), "cam2", text, time.Now())
	require.ErrorIs(t, err, policy.ErrSignature)
	_, err = token.Verify([]byte(signSecret), token.Play, "cam1", text, time.Now())
	require.Error(t, err, "a policy token is no server token")

	// -action play is the default, and allowed; the expiry rounds up.
	now := time.Unix(1_800_000_000, 400*int64(time.Millisecond))
	text, err = signTokenText([]string{"-config", path, "-stream", "cam1", "-ttl", "90s", "-policy", "geo", "-action", "play"}, now)
	require.NoError(t, err)
	exp, err = policy.Verify([]byte(policySecret), "cam1", text, now)
	require.NoError(t, err)
	assert.Equal(t, time.Unix(1_800_000_091, 0), exp)

	// The server's secret is not needed for a policy token.
	noServer := writeConfig(t, signConfig(t, "policies:\n  - code: geo\n    token_secret: \""+policySecret+"\"\n"), 0o600)
	code, out, errOut = signRun(t, "-config", noServer, "-stream", "cam1", "-ttl", "1h", "-policy", "geo")
	require.Equal(t, 0, code, errOut)
	_, err = policy.Verify([]byte(policySecret), "cam1", signedLine(t, out), time.Now())
	require.NoError(t, err)
}

func TestSignTokenPolicyRefuses(t *testing.T) {
	path := policyConfig(t)
	const stream = "zebra-cam-77"
	// A policy whose country rule needs a GeoIP DB the config does not
	// name: the config leaves it out.
	leftOut := writeConfig(t, signConfig(t, "policies:\n  - code: zebra-geo\n    token_secret: \""+policySecret+"\"\n    deny_countries: [VN]\n"), 0o600)
	const badStream = "openstreamer: sign-token: -stream is over 255 bytes or holds a control byte"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown code", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-policy", "zebra-policy"}, "openstreamer: sign-token: -policy names no policy of the config"},
		{"empty code", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-policy", ""}, "openstreamer: sign-token: -policy names no policy of the config"},
		{"no secret", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-policy", "open-zebra"}, "openstreamer: sign-token: the policy has no token_secret"},
		{"with -action publish", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-policy", "geo", "-action", "publish"}, "openstreamer: sign-token: -policy signs play tokens only: leave out -action or give play"},
		{"with -id", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-policy", "geo", "-id", "viewer-7"}, "openstreamer: sign-token: -policy takes no -id: a policy token has no ID"},
		{"with an empty -id", []string{"-config", path, "-stream", stream, "-ttl", "1h", "-policy", "geo", "-id", ""}, "openstreamer: sign-token: -policy takes no -id: a policy token has no ID"},
		{"left out by the config", []string{"-config", leftOut, "-stream", stream, "-ttl", "1h", "-policy", "zebra-geo"}, "openstreamer: sign-token: -policy names no policy of the config"},
		{"a control byte in -stream", []string{"-config", path, "-stream", stream + "\x01 1", "-ttl", "1h", "-policy", "geo"}, badStream},
		{"a long -stream", []string{"-config", path, "-stream", strings.Repeat("zebra", 52), "-ttl", "1h", "-policy", "geo"}, badStream},
		{"no -stream", []string{"-config", path, "-ttl", "1h", "-policy", "geo"}, "openstreamer: sign-token: -stream is required"},
		{"no -ttl", []string{"-config", path, "-stream", stream, "-policy", "geo"}, "openstreamer: sign-token: -ttl is required, a duration of at least 1s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := signRun(t, tc.args...)
			assert.Equal(t, 2, code)
			assert.Empty(t, out)
			assert.Equal(t, tc.want+"\n", errOut, "one line on stderr")
			for _, v := range []string{policySecret, signSecret, path, stream, "zebra", "viewer-7"} {
				assert.NotContains(t, errOut, v)
			}
		})
	}

	// -h shows -policy.
	_, _, errOut := signRun(t, "-h")
	assert.Contains(t, errOut, "[-policy CODE]")
}
