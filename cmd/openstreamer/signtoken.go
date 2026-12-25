package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

const signTokenUsage = "usage: openstreamer sign-token -config FILE -stream NAME -ttl DURATION [-id ID] [-action play|publish] [-policy CODE]\n"

// The refusals of sign-token. None quotes a flag's value or the secret.
var (
	errSignConfig   = errors.New("-config is required")
	errSignNoSecret = errors.New("the config has no sessions.token_secret")
	errSignStream   = errors.New("-stream is required")
	errSignTTL      = errors.New("-ttl is required, a duration of at least 1s")
	errSignAction   = errors.New("-action is play or publish")
	errSignEmptyID  = errors.New("-id is empty: leave it out for a token with no ID")
	errSignFlags    = errors.New("unknown or malformed flag")
	errSignArgs     = errors.New("unexpected arguments")

	errSignPolicy         = errors.New("-policy names no policy of the config")
	errSignPolicyStream   = errors.New("-stream is over 255 bytes or holds a control byte")
	errSignPolicyNoSecret = errors.New("the policy has no token_secret")
	errSignPolicyAction   = errors.New("-policy signs play tokens only: leave out -action or give play")
	errSignPolicyID       = errors.New("-policy takes no -id: a policy token has no ID")
)

// signToken is the sign-token subcommand: it signs a token with the
// config's sessions.token_secret and prints it, and a newline, on stdout.
// It is for any stream name, in the config or not, and either action.
// With -policy CODE it signs a play token in v1's format (internal/policy)
// with that policy's token_secret instead, which takes no -id.
//
// The config is read with config.ReadFile, never config.Open: Open removes
// the temp files of a crashed write, which beside a running server are a
// write in flight. Nothing on disk is created, changed or removed.
//
// Every failure is one line on stderr and exit 2. No message quotes the
// secret or a flag's value: the flag package's own messages are discarded.
func signToken(args []string, now time.Time, stdout, stderr io.Writer) int {
	text, err := signTokenText(args, now)
	switch {
	case errors.Is(err, flag.ErrHelp):
		_, _ = io.WriteString(stderr, signTokenUsage)
		return 0
	case err != nil:
		// A config error may list several, joined with "; ", and none of
		// them quotes the secret; Scrub and the line folding are a second
		// guard, as the server's own messages have.
		msg := strings.Join(strings.Fields(logging.Scrub(err.Error())), " ")
		_, _ = fmt.Fprintf(stderr, "openstreamer: sign-token: %s\n", msg)
		return 2
	}
	_, _ = fmt.Fprintln(stdout, text)
	return 0
}

// signTokenText parses args, reads the config and returns the token.
func signTokenText(args []string, now time.Time) (string, error) {
	fs := flag.NewFlagSet("openstreamer sign-token", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	path := fs.String("config", "", "the config file")
	stream := fs.String("stream", "", "the stream the token is for")
	ttl := fs.Duration("ttl", 0, "how long the token is valid")
	id := fs.String("id", "", "the token's ID, optional")
	action := fs.String("action", string(token.Play), "play or publish")
	code := fs.String("policy", "", "sign a policy token with this policy's secret")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", err
		}
		return "", errSignFlags
	}
	idSet, policySet := false, false
	fs.Visit(func(f *flag.Flag) {
		idSet = idSet || f.Name == "id"
		policySet = policySet || f.Name == "policy"
	})

	c := token.Claims{Action: token.Action(*action), Stream: *stream, ID: *id}
	switch {
	case fs.NArg() > 0:
		return "", errSignArgs
	case *path == "":
		return "", errSignConfig
	case *stream == "":
		return "", errSignStream
	case *ttl < time.Second:
		return "", errSignTTL
	case c.Action != token.Play && c.Action != token.Publish:
		return "", errSignAction
	case policySet && idSet:
		return "", errSignPolicyID
	case policySet && c.Action != token.Play:
		return "", errSignPolicyAction
	case idSet && *id == "":
		return "", errSignEmptyID
	}
	// Rounded up to the second, as the API's mint does: the token never
	// lives less than -ttl.
	c.Expires = token.ExpiresAfter(now, *ttl)

	raw, err := config.ReadFile(*path)
	if err != nil {
		return "", hideConfigPaths(err, *path) // no host path on stderr
	}
	parsed, _, err := config.ParseLenient(raw, config.Options{})
	if err != nil {
		return "", hideConfigPaths(err, *path)
	}
	if policySet {
		return signPolicyToken(parsed, *code, *stream, c.Expires)
	}
	secret := parsed.Doc.Sessions.TokenSecret
	if secret == "" {
		return "", errSignNoSecret
	}
	// Sign's errors are constants that quote nothing: a bad -id or
	// -stream is named by its own text.
	text, err := token.Sign([]byte(secret), c)
	if err != nil {
		return "", err
	}
	return text, nil
}

// signPolicyToken signs stream's play token until exp with the token_secret
// of the config's policy code. A policy the config left out is no policy of
// the config. No error quotes the code.
func signPolicyToken(parsed config.Parsed, code, stream string, exp time.Time) (string, error) {
	p, ok := parsed.Policies[code]
	if !ok {
		return "", errSignPolicy
	}
	if p.TokenSecret == "" {
		return "", errSignPolicyNoSecret
	}
	if !token.ValidStream(stream) { // as token.Sign refuses it: no stream has such a name
		return "", errSignPolicyStream
	}
	return policy.Sign([]byte(p.TokenSecret), stream, exp), nil
}
