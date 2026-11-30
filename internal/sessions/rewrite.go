package sessions

import (
	"bytes"
	"errors"
	"slices"
)

// maxRewrite is the largest playlist or manifest the wrapper rewrites; a
// larger one is answered 500, never served without the token.
const maxRewrite = 4 << 20

// The rewriter's errors. They quote nothing of the body or the token.
var (
	errRewriteSize    = errors.New("sessions: rewrite: body over 4 MiB")
	errRewriteElement = errors.New("sessions: rewrite: the manifest holds a URI the token cannot reach")
	errRewriteXML     = errors.New("sessions: rewrite: malformed manifest")
)

// rewrite appends to dst[:0] body with tok appended to every URI it holds
// (R-SE6): an MPD's when mpd, else an M3U8's. tok is a verified token's
// text, made of [A-Za-z0-9._-] only, so it needs no escaping in either.
// dst is reused when it is large enough, so a caller that keeps it
// allocates nothing in the steady state.
func rewrite(dst, body []byte, tok string, mpd bool) ([]byte, error) {
	if len(body) > maxRewrite {
		return nil, errRewriteSize
	}
	out := slices.Grow(dst[:0], len(body)+len(body)/2+256)
	if mpd {
		return rewriteMPD(out, body, tok)
	}
	return rewriteM3U8(out, body, tok), nil
}

// rewriteM3U8 appends tok to every URI line (not blank and not starting
// with "#") and to the quoted value of every URI attribute of an #EXT tag.
// Line ends, CR included, and everything else are kept byte for byte.
func rewriteM3U8(out, body []byte, tok string) []byte {
	for len(body) > 0 {
		var line []byte
		if i := bytes.IndexByte(body, '\n'); i >= 0 {
			line, body = body[:i+1], body[i+1:]
		} else {
			line, body = body, nil
		}
		content := line
		end := len(content)
		if end > 0 && content[end-1] == '\n' {
			end--
		}
		if end > 0 && content[end-1] == '\r' {
			end--
		}
		content = content[:end]
		switch {
		case isBlank(content):
			out = append(out, content...)
		case bytes.HasPrefix(content, []byte("#EXT")):
			out = appendTag(out, content, tok)
		case content[0] == '#':
			out = append(out, content...)
		default:
			// Blanks around the URI stay where they are.
			lead, trail := 0, len(content)
			for content[lead] == ' ' || content[lead] == '\t' {
				lead++
			}
			for content[trail-1] == ' ' || content[trail-1] == '\t' {
				trail--
			}
			out = append(out, content[:lead]...)
			out = appendURI(out, content[lead:trail], tok, "&")
			out = append(out, content[trail:]...)
		}
		out = append(out, line[end:]...)
	}
	return out
}

// isBlank reports whether b holds nothing but spaces and tabs.
func isBlank(b []byte) bool {
	for _, c := range b {
		if c != ' ' && c != '\t' {
			return false
		}
	}
	return true
}

// appendTag appends an #EXT tag line, with tok appended to the quoted value
// of each URI attribute of its attribute list (RFC 8216 §4.2: name=value
// pairs separated by commas, a quoted value holding no quote).
func appendTag(out, line []byte, tok string) []byte {
	colon := bytes.IndexByte(line, ':')
	if colon < 0 {
		return append(out, line...)
	}
	out = append(out, line[:colon+1]...)
	rest := line[colon+1:]
	for len(rest) > 0 {
		// The attribute's name runs to "=" or ","; a part without "=" (the
		// duration and title of EXTINF) is no attribute.
		i := indexAttrEnd(rest)
		if i < 0 {
			return append(out, rest...)
		}
		if rest[i] == ',' {
			out = append(out, rest[:i+1]...)
			rest = rest[i+1:]
			continue
		}
		name := rest[:i]
		out = append(out, rest[:i+1]...)
		rest = rest[i+1:]
		if len(rest) > 0 && rest[0] == '"' {
			j := bytes.IndexByte(rest[1:], '"')
			if j < 0 {
				return append(out, rest...)
			}
			val := rest[1 : 1+j]
			out = append(out, '"')
			if string(name) == "URI" {
				out = appendURI(out, val, tok, "&")
			} else {
				out = append(out, val...)
			}
			out = append(out, '"')
			rest = rest[2+j:]
		}
		if k := bytes.IndexByte(rest, ','); k >= 0 {
			out = append(out, rest[:k+1]...)
			rest = rest[k+1:]
			continue
		}
		return append(out, rest...)
	}
	return out
}

// appendURI appends uri with "token=tok" in its query, before a fragment:
// "?token=" when it has no query, else amp + "token=" ("&", or "&amp;" in
// XML). An empty URI, one with a scheme and one starting with "//" are
// appended as they are.
func appendURI(out, uri []byte, tok, amp string) []byte {
	if len(uri) == 0 || hasScheme(uri) || bytes.HasPrefix(uri, []byte("//")) {
		return append(out, uri...)
	}
	frag := len(uri)
	if i := bytes.IndexByte(uri, '#'); i >= 0 {
		frag = i
	}
	out = append(out, uri[:frag]...)
	if bytes.IndexByte(uri[:frag], '?') >= 0 {
		out = append(out, amp...)
	} else {
		out = append(out, '?')
	}
	out = append(out, "token="...)
	out = append(out, tok...)
	return append(out, uri[frag:]...)
}

// hasScheme reports whether uri starts with an RFC 3986 scheme and ":".
func hasScheme(uri []byte) bool {
	for i, c := range uri {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
		case i > 0 && ('0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'):
		case i > 0 && c == ':':
			return true
		default:
			return false
		}
	}
	return false
}

// rewriteMPD appends tok to the value of every unprefixed media and
// initialization attribute, in one pass over the bytes, with no XML
// parser: comments, processing instructions, CDATA and text (a BaseURL's
// included) are copied as they are. A manifest that holds a URI the token
// would not reach (a SegmentURL or Location element, a sourceURL, index or
// href attribute), a DOCTYPE (whose entities could hold one) or that is
// malformed is an error.
func rewriteMPD(out, body []byte, tok string) ([]byte, error) {
	for len(body) > 0 {
		i := bytes.IndexByte(body, '<')
		if i < 0 {
			return append(out, body...), nil
		}
		out = append(out, body[:i]...)
		body = body[i:]
		var open, skip string // a markup copied as it is: its start and its end
		switch {
		case bytes.HasPrefix(body, []byte("<!--")):
			open, skip = "<!--", "-->"
		case bytes.HasPrefix(body, []byte("<![CDATA[")):
			open, skip = "<![CDATA[", "]]>"
		case bytes.HasPrefix(body, []byte("<?")):
			open, skip = "<?", "?>"
		case bytes.HasPrefix(body, []byte("<!")):
			return nil, errRewriteElement // a DOCTYPE: its entities could hold a URI
		case bytes.HasPrefix(body, []byte("</")):
			open, skip = "</", ">"
		}
		if skip != "" {
			j := bytes.Index(body[len(open):], []byte(skip))
			if j < 0 {
				return nil, errRewriteXML
			}
			n := len(open) + j + len(skip)
			out = append(out, body[:n]...)
			body = body[n:]
			continue
		}
		var err error
		out, body, err = appendElement(out, body, tok)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// appendElement appends the start tag body starts with ("<name attrs>" or
// "<name attrs/>") and returns what follows it.
func appendElement(out, body []byte, tok string) ([]byte, []byte, error) {
	n := 1 + nameLen(body[1:])
	if n == 1 {
		return nil, nil, errRewriteXML
	}
	switch string(localName(body[1:n])) {
	case "SegmentURL", "Location":
		return nil, nil, errRewriteElement
	}
	out = append(out, body[:n]...)
	body = body[n:]
	for {
		ws := 0
		for ws < len(body) && isSpace(body[ws]) {
			ws++
		}
		out = append(out, body[:ws]...)
		body = body[ws:]
		switch {
		case len(body) == 0:
			return nil, nil, errRewriteXML
		case body[0] == '>':
			return append(out, '>'), body[1:], nil
		case bytes.HasPrefix(body, []byte("/>")):
			return append(out, "/>"...), body[2:], nil
		case ws == 0:
			return nil, nil, errRewriteXML
		}
		k := nameLen(body)
		if k == 0 {
			return nil, nil, errRewriteXML
		}
		name := body[:k]
		switch {
		case string(name) == "sourceURL", string(name) == "index", string(localName(name)) == "href":
			return nil, nil, errRewriteElement
		}
		p := k
		for p < len(body) && isSpace(body[p]) {
			p++
		}
		if p >= len(body) || body[p] != '=' {
			return nil, nil, errRewriteXML
		}
		p++
		for p < len(body) && isSpace(body[p]) {
			p++
		}
		if p >= len(body) || (body[p] != '"' && body[p] != '\'') {
			return nil, nil, errRewriteXML
		}
		q := body[p]
		e := bytes.IndexByte(body[p+1:], q)
		if e < 0 {
			return nil, nil, errRewriteXML
		}
		val := body[p+1 : p+1+e]
		out = append(out, body[:p+1]...)
		if string(name) == "media" || string(name) == "initialization" {
			if bytes.Contains(val, []byte("&#")) {
				return nil, nil, errRewriteElement // a character reference could hide a "?" or a "#"
			}
			out = appendURI(out, val, tok, "&amp;")
		} else {
			out = append(out, val...)
		}
		out = append(out, q)
		body = body[p+2+e:]
	}
}

// nameLen is the length of the XML name b starts with: what runs to a
// space, "=", "/", ">" or a quote.
func nameLen(b []byte) int {
	for i, c := range b {
		if isSpace(c) || c == '=' || c == '/' || c == '>' || c == '"' || c == '\'' || c == '<' {
			return i
		}
	}
	return len(b)
}

// localName is a qualified name without its prefix.
func localName(name []byte) []byte {
	if i := bytes.LastIndexByte(name, ':'); i >= 0 {
		return name[i+1:]
	}
	return name
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// indexAttrEnd is the index of the first "=" or "," of b, or -1.
func indexAttrEnd(b []byte) int {
	for i, c := range b {
		if c == '=' || c == ',' {
			return i
		}
	}
	return -1
}
