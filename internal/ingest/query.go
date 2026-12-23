package ingest

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// maxKeyShown is the longest query key an error quotes.
const maxKeyShown = 64

// The query keys of the inputs that send their query nowhere, in the order
// an error lists them. rtmpListenKeys are those of mode=listen.
var (
	udpKeys        = []string{ifaceKey}
	srtKeys        = []string{"mode", "latency", "streamid", "passphrase"}
	rtmpListenKeys = []string{"mode"}
)

// checkQuery refuses a query key that the server does not know on an input
// that sends its query nowhere: srt://, an rtmp(s):// input that listens and
// copy://, which knows none (parseUDP does it for udp://). Ignored without a
// word, it would look as if it worked. A pull over HTTP, RTMP or RTSP sends
// its query to the source, so any key may be meant for it.
func (p parsed) checkQuery() error {
	switch {
	case p.scheme == schemeSRT:
		return refuseUnknownKeys(p.u.RawQuery, "an srt:// input", srtKeys)
	case (p.scheme == schemeRTMP || p.scheme == schemeRTMPS) && p.spec.Passive:
		return refuseUnknownKeys(p.u.RawQuery, "an "+p.scheme+":// input with mode=listen", rtmpListenKeys)
	case p.scheme == schemeCopy && p.u.RawQuery != "":
		return errors.New("a copy:// input takes no query")
	}
	return nil
}

// unknownKeyError is refuseUnknownKeys' refusal of a key. It quotes the key
// only when that is a plain name: any other may be a value, or hold a pair
// that Redact hides.
type unknownKeyError struct{ key, takes string }

func (e *unknownKeyError) Error() string {
	if !plainKey(e.key) {
		return "unknown query key" + e.takes
	}
	return fmt.Sprintf("unknown query key %q%s", e.key, e.takes)
}

// refuseUnknownKeys refuses every key of raw, the raw query of input's URL,
// but those of known, and a piece url.ParseQuery would drop.
func refuseUnknownKeys(raw, input string, known []string) error {
	takes := ": " + input + " takes only " + known[0]
	if n := len(known); n > 1 {
		takes = ": " + input + " takes only " + strings.Join(known[:n-1], ", ") + " and " + known[n-1]
	}
	for piece := range strings.SplitSeq(raw, "&") {
		if piece == "" {
			continue
		}
		name, value, _ := strings.Cut(piece, "=")
		key, err := url.QueryUnescape(name)
		if err == nil {
			_, err = url.QueryUnescape(value)
		}
		if err != nil || strings.Contains(piece, ";") {
			return errors.New("the query cannot be read" + takes)
		}
		if !slices.Contains(known, key) {
			return &unknownKeyError{key: key, takes: takes}
		}
	}
	return nil
}

// plainKey reports whether key is 1 to maxKeyShown ASCII letters, digits,
// '_', '-' and '.'.
func plainKey(key string) bool {
	return key != "" && len(key) <= maxKeyShown && !strings.ContainsFunc(key, func(r rune) bool {
		letter := 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
		return !letter && (r < '0' || r > '9') && r != '_' && r != '-' && r != '.'
	})
}
