package soak

import (
	"bytes"
	"net/url"
	"regexp"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// The shapes of a secret or of a path. A JSON text shows a line break as \n
// and '&' as \u0026, so each stands beside the character it is.
var (
	guardShapeHash = regexp.MustCompile(`pbkdf2-[a-z0-9]+\$[0-9]+\$[A-Za-z0-9+/_-]`)
	guardShapePEM  = regexp.MustCompile(`-----BEGIN [A-Z]`)
	guardShapeHome = regexp.MustCompile(`/home/|/Users/|/root/|~/`)

	// A header line, at the start of a line or of a JSON string value, and
	// its value. A key has its quote before the colon, so it is none.
	guardShapeHeader = regexp.MustCompile(`(?im)(?:^|"|\\n)(?:proxy-)?authorization: +([^"\\\r\n]*)`)
	guardShapeBearer = regexp.MustCompile(`(?i)\bbearer +([A-Za-z0-9._~+/=-]+)`)
	// The name of a pair of a URL's query, up to its '='.
	guardShapePair = regexp.MustCompile(`(?:[?&]|\\u0026)([^\s"'<>\\&?#=]+)=`)
)

// guardShapes are the kinds of the shapes that text holds: "pbkdf2-hash",
// "pem-key", "layout-path" on the layout's paths, "home-path" outside them,
// and with headers also "authorization". What the server's own mask stands
// for is no shape.
func guardShapes(text []byte, layout []string, headers bool) []string {
	var kinds []string
	if guardShapeHash.Match(text) {
		kinds = append(kinds, "pbkdf2-hash")
	}
	if guardShapePEM.Match(text) {
		kinds = append(kinds, "pem-key")
	}
	inLayout := guardShapeLayout(text, layout)
	if len(inLayout) > 0 {
		kinds = append(kinds, "layout-path")
	}
	for _, m := range guardShapeHome.FindAllIndex(text, -1) {
		if !guardShapeWithin(m[0], inLayout) {
			kinds = append(kinds, "home-path")
			break
		}
	}
	if headers && guardShapeAuthorization(text) {
		kinds = append(kinds, "authorization")
	}
	return kinds
}

// guardShapeLayout are the places in text, [start, end), of the layout's
// paths. A path counts as whole segments only: /srv/media is in
// /srv/media/loop.mp4 and not in /srv/media2.
func guardShapeLayout(text []byte, layout []string) [][2]int {
	var out [][2]int
	for _, p := range layout {
		path := []byte(strings.TrimRight(p, "/"))
		if len(path) == 0 {
			continue
		}
		for from := 0; ; {
			i := bytes.Index(text[from:], path)
			if i < 0 {
				break
			}
			at := from + i
			if end := at + len(path); guardShapeEnds(text[end:]) {
				out = append(out, [2]int{at, end})
			}
			from = at + 1
		}
	}
	return out
}

// guardShapeEnds reports whether a path segment ends before rest. Dots that
// nothing of a name follows are the end of a sentence.
func guardShapeEnds(rest []byte) bool {
	rest = bytes.TrimLeft(rest, ".")
	if len(rest) == 0 {
		return true
	}
	c := rest[0]
	return c != '-' && c != '_' && (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z')
}

// guardShapeWithin reports whether a place is in one of spans.
func guardShapeWithin(at int, spans [][2]int) bool {
	for _, s := range spans {
		if s[0] <= at && at < s[1] {
			return true
		}
	}
	return false
}

// guardShapeAuthorization reports whether text shows a credential by the
// place it stands in: the value of an Authorization or Proxy-Authorization
// header, a token after "Bearer", or the value of a query pair with a secret
// name.
func guardShapeAuthorization(text []byte) bool {
	for _, m := range guardShapeHeader.FindAllSubmatch(text, -1) {
		value := strings.Fields(string(m[1]))
		if len(value) == 2 { // a scheme, and what follows it
			value = value[1:]
		}
		if len(value) > 1 || len(value) == 1 && !guardShapeMasked(value[0]) {
			return true
		}
	}
	for _, m := range guardShapeBearer.FindAllSubmatch(text, -1) {
		if !guardShapeMasked(string(m[1])) {
			return true
		}
	}
	for _, m := range guardShapePair.FindAllSubmatchIndex(text, -1) {
		name := string(text[m[2]:m[3]])
		if n, err := url.QueryUnescape(name); err == nil {
			name = n
		}
		if !redact.SecretName(name) {
			continue
		}
		value := text[m[1]:]
		if i := bytes.IndexAny(value, "&?#\"'<>\\` \t\r\n"); i >= 0 {
			value = value[:i]
		}
		if !guardShapeMasked(string(value)) {
			return true
		}
	}
	return false
}

// guardShapeMasked reports whether a value shows nothing: it is empty or the
// server's mask, but for the punctuation of the text around it.
func guardShapeMasked(value string) bool {
	value = strings.TrimRight(value, ".,:;!)]}")
	return value == "" || value == redact.Mask
}
