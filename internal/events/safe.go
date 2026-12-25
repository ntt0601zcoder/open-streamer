package events

import (
	"encoding/json"
	"unicode/utf8"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// maxErrorBytes is the most bytes of an Error's text before the ellipsis.
const maxErrorBytes = 1024

// ellipsis ends an Error's text that was cut.
const ellipsis = "…"

// URL is a URL as an event shows it, redacted. It is made only by
// RedactURL; no conversion from a raw string compiles.
type URL struct{ s string }

// RedactURL returns raw redacted exactly as the stream's status shows it
// (spec.RedactURL): a literal VOD path as written, credentials, secret
// query values and RTMP stream keys hidden.
func RedactURL(raw string) URL { return URL{s: spec.RedactURL(raw)} }

// String returns the redacted text.
func (u URL) String() string { return u.s }

// GoString returns the redacted text, so %#v prints no secret.
func (u URL) GoString() string { return u.s }

// MarshalJSON encodes the redacted text as a JSON string.
func (u URL) MarshalJSON() ([]byte, error) { return json.Marshal(u.s) }

// Error is an error's text as an event shows it: scrubbed of secrets and
// cut. It is made only by ErrorOf or ErrorText.
type Error struct{ s string }

// ErrorOf returns err's text as an Error (ErrorText); a nil err gives the
// empty text.
func ErrorOf(err error) Error {
	if err == nil {
		return Error{}
	}
	return ErrorText(err.Error())
}

// ErrorText returns s with every URL in it redacted (logging.Scrub), cut
// to 1024 bytes on a UTF-8 boundary with "…" appended when cut.
func ErrorText(s string) Error {
	s = logging.Scrub(s)
	if len(s) <= maxErrorBytes {
		return Error{s: s}
	}
	cut := maxErrorBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return Error{s: s[:cut] + ellipsis}
}

// String returns the text.
func (e Error) String() string { return e.s }

// GoString returns the text, so %#v prints nothing else.
func (e Error) GoString() string { return e.s }

// MarshalJSON encodes the text as a JSON string.
func (e Error) MarshalJSON() ([]byte, error) { return json.Marshal(e.s) }
